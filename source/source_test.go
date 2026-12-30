package source

import (
	"strings"
	"testing"

	"github.com/qumine/cache/digest"
)

const sha1sum = "145ff0858209bcfc164859ba735d4199aafa1eea"

func table(t *testing.T, config string) *Table {
	t.Helper()
	tab, err := Load([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

// A request may only reach files of a source that is on, by the one spelling of
// their address.
func TestFind(t *testing.T) {
	tab := table(t, "enable: [mojang]")
	mojang := "/piston-data.mojang.com/v1/objects/" + sha1sum + "/server.jar"
	for target, want := range map[string]string{
		mojang: "mojang",
		"/fill-data.papermc.io/v1/objects/ab/paper-1.7.10-2025.jar":                               "papermc",
		"/github.com/Pumpkin-MC/Pumpkin/releases/download/0.3.0%2B26.4-26.70/pumpkin":             "pumpkin",
		"/api.purpurmc.org/v2/purpur/26.3/2662/download":                                          "purpur",
		"/maven.fabricmc.net/net/fabricmc/intermediary/1.16.5/intermediary-1.16.5.jar":            "fabric",
		"/download.geysermc.org/v2/projects/geyser/versions/2.13.0/builds/1/downloads/standalone": "geyser",
		mojang + "?x=1": "", mojang + "#x": "", mojang + "/": "", mojang + "%2f": "", mojang + "/..": "",
		"/piston-data.mojang.com/v1/objects/": "", "/piston-data.mojang.com/v1/other/server.jar": "",
		"/piston-data.mojang.com/v1/objects/" + sha1sum + "/client.jar":            "",
		"/piston-data.mojang.com/v1/objects/../objects/" + sha1sum + "/server.jar": "",
		"/piston-data.mojang.com/v1/objects/%2e%2e/x/server.jar":                   "",
		"/piston-data.mojang.com/v1/objects/x%2fy/server.jar":                      "",
		"/piston-data.mojang.com/v1/objects/x%5cy/server.jar":                      "",
		"/piston-data.mojang.com/v1/objects//server.jar":                           "",
		"/piston-data.mojang.com/v1/objects/%00/server.jar":                        "",
		"/piston-data.mojang.com:443/v1/objects/" + sha1sum + "/server.jar":        "",
		"/PISTON-DATA.mojang.com/v1/objects/" + sha1sum + "/server.jar":            "",
		"/user@piston-data.mojang.com/v1/objects/" + sha1sum + "/server.jar":       "",
		"/piston-data.mojang.com.evil.example/v1/objects/a/server.jar":             "",
		"/127.0.0.1/v1/objects/a/server.jar":                                       "",
		"/maven.minecraftforge.net/net/minecraftforge/forge/1/forge-installer.jar": "", // off
		"http://piston-data.mojang.com/v1/objects/a/server.jar":                    "",
		"/": "", "": "", "//": "", "/healthz": "",
	} {
		s, address := tab.Find(target)
		got := ""
		if s != nil {
			got = s.Name
			if address != "https:/"+target {
				t.Errorf("%q has the address %q", target, address)
			}
			if !s.Has(address) {
				t.Errorf("%s doesn't know its own address %s", got, address)
			}
		}
		if got != want {
			t.Errorf("Find(%q) = %q, want %q", target, got, want)
		}
	}
}

func TestAccepts(t *testing.T) {
	tab := table(t, "enable: [mojang]")
	s, address := tab.Find("/piston-data.mojang.com/v1/objects/" + sha1sum + "/server.jar")
	other := strings.Repeat("a", 40)
	for _, tt := range []struct {
		digest   string
		ok, sure bool
	}{
		{"sha1:" + sha1sum, true, true},
		{"sha1:" + other, false, false}, // not the one in the address
		{"sha256:" + strings.Repeat("a", 64), true, false},
		{"sha512:" + strings.Repeat("a", 128), false, false},
	} {
		d, err := digest.Parse(tt.digest)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Accepts(address, d); (err == nil) != tt.ok || s.Vouches(address, d) != tt.sure {
			t.Errorf("%s: %v, vouches %v", tt.digest, err, s.Vouches(address, d))
		}
	}
}

// Files whose terms somebody has to read first are off until they are switched
// on.
func TestDefaults(t *testing.T) {
	tab := table(t, "")
	for _, s := range tab.Sources {
		if want := s.Name == "mojang" || s.Name == "bedrock" || s.Name == "forge"; s.Off != want {
			t.Errorf("%s is off: %v, want %v", s.Name, s.Off, want)
		}
	}
	if s, _ := tab.Find("/piston-data.mojang.com/v1/objects/" + sha1sum + "/server.jar"); s != nil {
		t.Error("Mojang's files are served by default")
	}
	tab = table(t, "enable: [mojang]\ndisable: [papermc]\npools: {software: {size: 1Gi, idle: 7d}}\nblocked: ['sha1:"+sha1sum+"']\n"+
		"sources:\n- {name: leaf, urls: ['https://files.example/x/'], digests: [sha512], pool: tools, maxFile: 1Mi}")
	d, _ := digest.Parse("sha1:" + sha1sum)
	if tab.Source("mojang").Off || !tab.Source("papermc").Off || tab.Pools["software"].Size != 1<<30 || !tab.Blocked(d) || tab.Source("leaf").MaxFile != 1<<20 {
		t.Errorf("the configuration isn't applied: %+v", tab)
	}
}

func TestLoadRefuses(t *testing.T) {
	source := func(fields string) string {
		return "sources:\n- {name: x, digests: [sha256], pool: tools, maxFile: 1Mi, " + fields + "}"
	}
	for name, config := range map[string]string{
		"an unknown field":            "mirrors: []",
		"an unknown source":           "enable: [nobody]",
		"a second document":           "enable: [mojang]\n---\nnonsense: 1",
		"a source twice":              source("urls: ['https://a.example/']") + "\n- {name: x}",
		"http":                        source("urls: ['http://a.example/']"),
		"no slash at the end":         source("urls: ['https://a.example/files']"),
		"a port":                      source("urls: ['https://a.example:444/']"),
		"a way out of the path":       source("urls: ['https://a.example/a/../']"),
		"a host without a dot":        source("urls: ['https://localhost/']"),
		"a redirect to an address":    source("urls: ['https://a.example/'], redirects: ['https://b.example']"),
		"a file larger than its pool": "sources:\n- {name: x, urls: ['https://a.example/'], digests: [sha256], pool: tools, maxFile: 3Gi}",
		"an unknown pool":             "sources:\n- {name: x, urls: ['https://a.example/'], digests: [sha256], pool: none, maxFile: 1Mi}",
		"an unknown digest":           "sources:\n- {name: x, urls: ['https://a.example/'], digests: [md5], pool: tools, maxFile: 1Mi}",
		"a size without a number":     "pools: {tools: {size: Gi}}",
		"a blocked file by name":      "blocked: [server.jar]",
	} {
		if _, err := Load([]byte(config)); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}
