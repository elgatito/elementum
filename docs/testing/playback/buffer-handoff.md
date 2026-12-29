# Next episode stuck at 99% in memory

During the Tox3 transition from Charmed S01E05 to S01E06 on 18 December
2026, `/info` showed `+3++` and `+++`. The new episode has no HTTP reader
until startup buffering finishes. The buffer ticker therefore renews missing
deadlines before playback. Background prefetch keeps its lower priority
during playback. Only verified pieces count as complete.

## Elementum regression tests

The fixture in `bittorrent/buffer_handoff_test.go` sets piece 1278 to
511/512 and leaves the download queue empty. This fraction models a lost
request. The device log did not provide an actual block count.

- After 30 ticks the missing piece must still have a deadline and playback must wait.
- Verification must advance the buffer from 99% to 100% and signal completion once.
- Only missing pieces get renewed deadlines, and only before playback.
- If piece 1277 is evicted while 1278 completes, request 1277 again.

~~~sh
GOWORK=off CGO_ENABLED=1 go test -mod=readonly ./bittorrent -run TestBufferHandoff -v
~~~

## Native storage investigation, 17 December 2026

The separate libtorrent-go harness compiled `trim`, `find_last_buffer`,
`remove_piece`, `restore_piece` and membership checks from `memory_storage.hpp`.
A stub recorded session calls. Both `9065d8d` and the dependency pinned at
the time, `9bc4688`, produced the same initial results.

| Check | Result | Observation |
| --- | --- | --- |
| Reservation | Pass | Reserving piece 0 evicted piece 1. |
| Equal priorities | Fail | Both pieces had priority 7. Only 0 belonged to the reader. The older piece 0 was evicted, its deadline cleared and priority set to 0. `is_readered` used priority instead of the reader bit. |
| Picker thread | Fail | The worker running `trim` also called `we_dont_have` synchronously. The harness could not establish a race or memory corruption. |

The initial comparison excluded `0f7fee7`, which moved work to the session
thread. In a later four-check run the two baselines failed three checks
each. All four passed at `d9d3ba7`. That local revision first looks outside
reader ranges and dispatches picker updates to the session thread. A mock
queue confirmed that reallocating a buffer cancels a pending reset.

The header and generated SWIG wrapper passed C++14 syntax checks against
libtorrent 1.2.20 headers (`2e537ee7`) with deprecated APIs disabled.
The historical Elementum pin excluded `d9d3ba7`. The current branch pins
`9065d8d`. These results do not establish that the native fix ships with
Elementum. The combined 1.2.20 build, ThreadSanitizer and Tox3 playback
were outside the 17 December run.

## Reproduce the native comparison

Run each command separately from libtorrent-go in
`elementumorg/libtorrent-go:linux-x64` with the shared Go module cache.
Both originally exited 1. At the fixed revision the first exited 0 and
the historical dependency still exited 1.

~~~sh
sh test/playback_eviction.sh
sh test/playback_eviction.sh "$(go env GOPATH)"/pkg/mod/github.com/\!elementum\!org/libtorrent-go@*9bc4688d6560/memory_storage.hpp
~~~

Test both branches together under memory pressure on Tox3. Check episode
transitions and watched markers, and trace the picker in a real session
under ThreadSanitizer.
