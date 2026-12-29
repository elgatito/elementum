# Episode progress during Up Next

Kodi can switch files while Elementum reads playback time. A resumed
position from the next episode could then overwrite the previous episode's
progress. Similar durations make it unreliable to identify a file by its
duration alone.

`readWatchSample` checks the file again after reading the time. A confirmed
switch discards the sample. An unavailable path, RPC error or invalid time
leaves the status unknown. A backwards seek within the same file remains
valid.

## Regression coverage

`TestReadWatchSample` simulates a file change during the read. Cases include
a next episode resumed at 515 seconds, similar durations and a Tox3
transition reporting −0.028 seconds. It also checks missing positions,
negative values, NaN, zero duration and a valid seek back to one second.

~~~sh
GOWORK=off CGO_ENABLED=1 go test -mod=readonly ./bittorrent -run TestReadWatchSample -v
~~~

The unit test supplies the RPC response and file status. To verify the
full transition in Kodi, finish one episode and resume the next at a saved
position. Check the first episode's watched marker and the second episode's
resume point independently.
