# HTTP range requests stall during a seek

A ready range can stall when Go tries to identify a video by reading the
start of the file. This can happen on the first request. Elementum now
sets the content type before calling `http.FileServer` and falls back to
`application/octet-stream` for unknown types.

## Tox3 S01E04 investigation, 18 December 2026

On Elementum `4844b66` and libtorrent-go `af384ef`, three runs each produced
six passes and four failures across the six HTTP cases below and the four
[reader position tests](reader-deadlines.md). The count excludes the HTTP
parent test. Recalculating reader priorities addressed the stale position
in the fixture but could not prevent MIME detection from reading byte zero.
The tests did not reproduce Kodi's 149-second freeze.

| Original HTTP case | Result | Observation |
| --- | --- | --- |
| explicit-mime | Pass | After a timeout, setting `video/x-matroska` limited reads to the target piece. |
| mkv | Fail | With the target ready and the start missing, no response arrived within two seconds. |
| mkv-cold | Fail | The first request stalled without any earlier timeout. |
| mkv-first-ready | Pass | With the start available, the server read pieces 889, 1065 and 1065. |
| unknown-mime | Fail | An unknown extension and a missing first piece led to a timeout. |
| unknown-mime-first-ready | Pass | With the start available, reads matched the MKV case. |

These are historical outcomes. The current test also checks the response
type and rejects reads outside the target piece even when the start is ready.

## Method

The localhost client exercised real `net/http.FileServer`, `StripPrefix`,
`TorrentFSEntry` and `MemoryFile` code. The fixture supplied file opening,
storage data and the torrent handle. It used 8 MiB pieces and logged offsets
15,859,712 and 1,476,563,085. The file size of 1,656,185,051 bytes and its
torrent offset were synthetic, so the piece numbers are illustrative.

Each request covered 4096 bytes. The first timed out after 250 ms and the
second had a two-second limit. The cold case skipped the first request.
Successful responses matched every byte, HTTP 206, `Content-Length: 4096`
and `Content-Range: bytes 1476563085-1476567180/1656185051`. Server reads
after cancellation do not prove delivery to the client.

In Docker, `mime.TypeByExtension(".mkv")` returned an empty string.
For an unknown type, Go's `serveContent` in `net/http/fs.go` reads up to
512 bytes from the start before applying the range. The original `/files/`
route in `main.go` supplied no type. ADB checks on Tox3 found no system
tables in any of the six paths in `mime/type_unix.go`. MKV results can vary
on systems with a registered type. The unknown extension controls for this.

## Device evidence and limits

In `kodi.old.log`, curl requested offset 566,333,800 at 11:55:30.728.
Elementum waited for piece 891 twelve milliseconds later. At 11:58:14.399
curl requested 15,859,712 and the same wait appeared eight milliseconds
later. MIME detection could explain this pattern. The log cannot assign
every wait to one reader. Trace the range, MIME type, first read and seek
under one HTTP request ID on Tox3.

The local libtorrent-go harness passed all ten checks both normally and
under ThreadSanitizer. In `roundtrip_after_eviction`, four cycles evicted
and refilled 8 MiB with different data, writing the second half first.
Both `readv` and `read` returned every expected byte after deferred eviction.
This covered isolated methods from `memory_storage.hpp` with a simulated
queue. Network downloads, real torrent SHA-1 verification and the source of
`hash_failed_alert` remain unverified.

## Reproduction

In `elementumorg/libtorrent-go:linux-x64`, run the Go command from Elementum
with its pinned dependency and the remaining commands from the local
libtorrent-go checkout.

~~~sh
GOWORK=off CGO_ENABLED=1 go test -mod=readonly ./bittorrent -run TestSeek -v -count=3 -timeout 60s
sh test/playback_eviction.sh
sed 's/-std=c++14/-std=c++14 -fsanitize=thread -g -O1 -no-pie/' test/playback_eviction.sh >/tmp/tsan.sh
sh /tmp/tsan.sh
~~~

Loss of file size in `CCurlFile` after reconnect, peer queue exhaustion and
the full freeze require live Kodi and torrent traces. The investigation
left device settings and code unchanged.
