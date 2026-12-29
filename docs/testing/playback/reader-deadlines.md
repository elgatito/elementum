# Playback stalls at piece boundaries

The active reader needs deadlines for missing pieces even while the next
episode buffers. Elementum limits urgent requests to the available piece
indices, spaces deadlines at 0, 100 and 200 ms, and compares the entire
priority vector. The periodic pass restores missing deadlines even when the
vector is unchanged. See [libtorrent streaming](https://www.libtorrent.org/streaming.html)
for the distinction between ordinary priority and time-critical scheduling.
A missing deadline alone cannot establish that throughput was insufficient.

## Tox3 investigation, 17 December 2026

Revision IDs in these notes identify the original test runs before history
was reorganized. All three projects used `codex/vkuz-playback-regression-tdd`
with their respective `origin/master` revisions as baselines.

The S02E08 fixture used 8 MiB pieces, a file offset of 49,984,085,797 bytes
and a file size of 1,656,185,051 bytes. Reading began at the last byte of
piece 5963. The tests used real Go methods and SWIG vectors with a recording
`TorrentHandle`. They did not simulate peers, transfer rates or curl timeouts.

| Test on Elementum `a6f100a` | Result | Observation |
| --- | --- | --- |
| TestPlaybackDeadlineSpacing | Fail | Pieces 5964–5966 received −590436, −590435 and −590434 ms because of `i-piece*100`. Both affected branches already had the arithmetic fix in `239461d`, so this alone cannot explain the incident. |
| TestPlaybackReadyPiecePrefetch | Fail | Piece 5964 had priority 5 and no deadline before the boundary. This test specifies the proposed prefetch policy. |
| TestPlaybackBufferingActiveReader | Fail | With both playing and buffering flags set and demand on 6100, a direct request for 5964 set no deadline. Whether both flags overlapped on the device is unknown. |
| TestPlaybackInteriorPriority | Fail | Only the first vector was sent when an interior priority changed from 5 to 7 with unchanged endpoints and length. |
| TestPlaybackLostDeadline | Fail | A second request failed to restore an externally removed deadline. |
| TestPlaybackWindowReturn | Fail | Moving ten pieces forward and back restored priority 7 with `awaiting=true` but no deadline. The recorder drops deadlines at priority zero following [RC_1_1 remove_time_critical_pieces](https://raw.githubusercontent.com/arvidn/libtorrent/760f94862ef6b76a13bba0a68d55ca6507aef7c2/src/torrent.cpp). |
| TestPlaybackLastPiece | Fail | For 6200 pieces the reader requested 6199, 6200 and 6201. The last two indices were invalid. |
| TestPlaybackAvailableBoundary | Pass | Both bytes arrived when both adjacent pieces were present. |
| TestPlaybackDisconnectAtBoundary | Pass | Cancellation returned the first available byte and `context.Canceled` at the missing piece. |
| TestWaitForPieceStopsWhenClientLeaves | Pass | The existing test stopped waiting about 50 ms after disconnection. |

Each of three baseline runs had eight failures including the directory
refresh test and three passing controls. At `1f2bddb` all 28 bittorrent tests
passed three times, including deadline recovery without resending the vector,
idle readers and EOF. That revision temporarily suppressed automatic refresh.

## Reader position after a seek, 18 December 2026

The original S01E04 tests used Elementum `4844b66` and libtorrent-go
`af384ef`. Only tests and notes changed during that investigation.

| Test | Result | Observation |
| --- | --- | --- |
| TestSeekUpdatesReaderBeforePrioritization | Fail | Immediately after seeking, old piece 891 had priority 6 and target 1065 had priority 0. |
| TestSeekPeriodicRecovery | Pass | One manual call to `PrioritizePieces` assigned a 0 ms deadline to the target. The test did not measure the timer interval. |
| TestSeekDoesNotReadIntermediatePieces | Pass | Direct seek and read touched only 1065. There was no sequential read through 1.46 GB. |
| TestSeekOverlayTracksTorrentProgress | Pass | With fixed data and position, the overlay followed injected torrent progress of 63.99%, 50.93% and 54.82%. The source of those fluctuations in libtorrent remains unknown. |

The current reader moves the file position before recalculating priorities
on a successful absolute seek. The historical failure describes the old baseline.

## Reproduction and limits

Run from Elementum in `elementumorg/libtorrent-go:linux-x64`. The original
environment used Go 1.27.3, SWIG 4.6.0 and libtorrent 1.1.14. A separate
checkout contained local copies of `default_settings.xml` and `ui/strings`.
Disabling the workspace keeps the local module from overriding `go.mod`.

~~~sh
GOWORK=off CGO_ENABLED=1 go test -mod=readonly ./bittorrent -run 'TestPlayback|TestWaitForPieceStopsWhenClientLeaves' -v -count=3
GOWORK=off CGO_ENABLED=1 go test -mod=readonly ./bittorrent -timeout 90s -v -count=3
~~~

The tests did not reproduce the 32.5-second Tox3 delay. Compare memory and
disk on a controlled torrent. For piece 5964, record peer availability,
block requests, deadlines, priority, eviction and HTTP disconnect time.
Check prefetch while the next episode buffers before attributing the stall
to any one mechanism.
