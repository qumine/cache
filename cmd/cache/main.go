// Command cache keeps one checked copy of public files for many clients. Run a
// single one on a private network, with a disk of its own.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/qumine/cache"
	"github.com/qumine/cache/monitoring"
	"github.com/qumine/cache/source"
	"github.com/qumine/cache/store"
	"github.com/qumine/cache/upstream"
)

// version is set when a release is built.
var version = "dev"

// perFile is a block of the disk for the end of a file, and one for its
// description.
const perFile = 8 << 10

type options struct {
	listen, metrics, dir, config string
	keepFree, room               source.Size
	perDay, clientPerDay         source.Size
	limits                       cache.Limits
}

func main() {
	o := options{keepFree: 1 << 30, room: 3 << 30, limits: cache.DefaultLimits}
	o.perDay, o.clientPerDay = source.Size(o.limits.BytesPerDay), source.Size(o.limits.ClientBytesPerDay)
	fs := flag.NewFlagSet("cache", flag.ExitOnError)
	fs.StringVar(&o.listen, "listen", "127.0.0.1:8090", "`address` to answer on, inside a private network only")
	fs.StringVar(&o.metrics, "metrics-bind-address", "0", "`address` for Prometheus metrics (0 for none)")
	fs.StringVar(&o.dir, "dir", "/cache", "`directory` for the files, which nothing else uses")
	fs.StringVar(&o.config, "config", "", "configuration `file` that changes the built-in sources")
	size(fs, &o.keepFree, "keep-free", "how much of the disk stays free")
	size(fs, &o.room, "download-room", "how much more of the disk is for downloads that run")
	size(fs, &o.perDay, "bytes-per-day", "the most to download in a day (0 for no limit)")
	size(fs, &o.clientPerDay, "client-bytes-per-day", "the most to download in a day for one client address (0 for no limit)")
	fs.IntVar(&o.limits.Downloads, "downloads", o.limits.Downloads, "downloads that run at once (0 for no limit)")
	fs.IntVar(&o.limits.Queue, "queue", o.limits.Queue, "downloads that may wait")
	fs.IntVar(&o.limits.Requests, "requests", o.limits.Requests, "requests answered at once (0 for no limit)")
	fs.IntVar(&o.limits.ClientDownloads, "client-downloads", o.limits.ClientDownloads, "downloads at once for one client address (0 for no limit)")
	fs.IntVar(&o.limits.ClientRequests, "client-requests", o.limits.ClientRequests, "requests at once from one client address (0 for no limit)")
	check := fs.Bool("check", false, "check the configuration and exit")
	show := fs.Bool("version", false, "print the version and exit")
	_ = fs.Parse(os.Args[1:])
	if *show {
		fmt.Println(version)
		return
	}
	o.limits.BytesPerDay, o.limits.ClientBytesPerDay = int64(o.perDay), int64(o.clientPerDay)
	log, err := monitoring.Logger(os.Stderr, "qumine-cache")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	table, err := load(o.config)
	if err == nil {
		err = o.limits.Check()
	}
	if err == nil {
		err = o.fits(table)
	}
	if err != nil {
		log.Error("invalid configuration", "err", err)
		os.Exit(2)
	}
	if *check {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	err = serve(ctx, log, o, table)
	stop()
	if err != nil {
		log.Error("cache stopped", "err", err)
		os.Exit(1)
	}
}

func size(fs *flag.FlagSet, s *source.Size, name, usage string) {
	fs.Func(name, fmt.Sprintf("%s, a `size` such as 1Gi (default %dGi)", usage, *s>>30), func(v string) (err error) {
		*s, err = source.ParseSize(v)
		return err
	})
}

// fits reports a source whose largest file has no room to be downloaded.
func (o options) fits(table *source.Table) error {
	for _, s := range table.Sources {
		if !s.Off && s.MaxFile > o.room {
			return fmt.Errorf("source %q: maxFile is more than --download-room", s.Name)
		}
		if !s.Off && s.MaxFile+perFile > table.Pools[s.Pool].Size {
			return fmt.Errorf("source %q: a file of maxFile doesn't fit into its pool, as each file counts %d KiB more", s.Name, perFile>>10)
		}
	}
	return nil
}

func load(name string) (*source.Table, error) {
	var config []byte
	if name != "" {
		var err error
		if config, err = os.ReadFile(name); err != nil {
			return nil, err
		}
	}
	return source.Load(config)
}

func serve(ctx context.Context, log *slog.Logger, o options, table *source.Table) error {
	pools, total := map[string]store.Pool{}, int64(0)
	for name, p := range table.Pools {
		pools[name] = store.Pool{Size: int64(p.Size), Idle: time.Duration(p.Idle)}
		total += int64(p.Size)
	}
	// The store reports to the metrics, which read the store.
	var metrics *cache.Metrics
	files, err := store.Open(store.Config{
		Dir: o.dir, Pools: pools, KeepFree: int64(o.keepFree), Drafts: int64(o.room),
		PerFile: perFile,
		Pool: func(k store.Key, size int64) (string, bool) {
			s := table.Source(k.Source)
			if s == nil || s.Off || size > int64(s.MaxFile) || table.Blocked(k.Digest) || !s.Has(k.Address) || s.Accepts(k.Address, k.Digest) != nil {
				return "", false
			}
			return s.Pool, true
		},
		OnEvict: func(e store.Eviction) {
			if metrics != nil {
				metrics.Evicted(e)
			}
		},
	})
	if err != nil {
		return fmt.Errorf("opening the store: %w", err)
	}
	metrics = cache.NewMetrics(files)
	metrics.Prepare(table)
	stop, err := monitoring.Listen(o.metrics, log, metrics.Collectors()...)
	if err != nil {
		return err
	}
	defer stop()
	handler := cache.New(cache.Options{
		Table: table, Store: files, Limits: o.limits, Metrics: metrics, Log: log,
		Upstream: upstream.New(upstream.Config{UserAgent: "QuMine-Cache/" + version + " (https://github.com/qumine/cache)"}),
	})
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Minute,
		IdleTimeout:       45 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelDebug),
	}
	ln, err := net.Listen("tcp", o.listen)
	if err != nil {
		return err
	}
	go func() {
		tick := time.NewTicker(time.Hour)
		defer tick.Stop()
		for {
			files.Sweep()
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	var on []string
	for _, s := range table.Sources {
		if !s.Off {
			on = append(on, s.Name)
		}
	}
	log.Info("cache listening", "version", version, "addr", ln.Addr().String(), "sources", on, "bytes", total)
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(ln) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	// Clients go on without the cache, so a slow one doesn't hold it up long.
	last, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := server.Shutdown(last); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return server.Close()
}
