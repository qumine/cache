# Requests

This is the contract between the cache and its clients. It only grows: a new version answers old requests as before.

```http
GET /maven.fabricmc.net/net/fabricmc/intermediary/1.21.1/intermediary-1.21.1.jar HTTP/1.1
Host: downloads.qumine-cache.svc:8090
X-Expected-Digest: sha256:<64 lowercase hex digits>
```

- **The path** is the host and the escaped path of the file's `https` address, exactly as the site has it. An address with a port, a query or a user name can't be asked for.
- **`X-Expected-Digest`** is required: `sha1`, `sha256` or `sha512`, a colon and the checksum in lowercase hex. Each source accepts the algorithms its site publishes.
- **`GET` and `HEAD`** work, also with `Range`. Send no credentials and no cookies. Conditions such as `If-None-Match` are ignored: the answer is always the file.
- **`Cache-Control: only-if-cached`** asks for a file only if it is there. Nothing is downloaded.

## Answers

| Status | `X-Cache-Reason` | Meaning | What a client should do |
| --- | --- | --- | --- |
| 200, 206 | | The file, or the part asked for. `X-Cache` says `HIT` or `MISS`. | Check the file itself too |
| 416 | `range` | The file doesn't have the part asked for | Fix the client |
| 400 | `digest`, `credentials` | The request isn't valid | Fix the client. Download from the site |
| 404 | `not-a-source` | The cache doesn't have this site, or it is switched off | Download from the site |
| 410 | `blocked` | The administrator blocked this file | **Stop.** Don't download it elsewhere |
| 502 | `mismatch`, `not-found`, `too-large`, `unavailable` | The site didn't deliver the expected file | Download from the site, with the usual checks |
| 503 | `busy`, `no-room` | The cache can't take the request now | Download from the site |
| 504 | `not-cached` | The file isn't there, and the request asked for no download | Ask the site |

## How a client stays safe

1. **Always check the file yourself.** The cache checks too, but the connection to it isn't encrypted.
2. **Never wait long.** The answer to a first request starts only once the whole file is there and checked. Give up after a while and download directly: the cache goes on, and has the file for the next client.
3. **Try once.** Leave repeated tries to the direct download, and start that from the first byte.
4. **Stop asking after repeated faults,** such as no connection. 404, 503 and 504 are no faults.
5. **Send only public addresses.** A private address or one with a secret in it has no place in a request to another program.
