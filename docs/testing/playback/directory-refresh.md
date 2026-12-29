# Directory refresh after playback

Elementum requests a deferred refresh after updating playback state.
The Kodi add-on can then wait for navigation to finish. Older add-ons
receive one ordinary refresh only if bjsonrpc explicitly reports that the
new method is missing. Other errors do not trigger a retry because the
request may already have reached the add-on. Without Kodi there is no call.

## Original behavior, 17 December 2026

On Elementum `a6f100a`, `TestPlaybackDirectoryRefresh` reset its counter
after a control RPC. With 99.966423% progress, Kodi ID 0 and Trakt retries
disabled, `UpdateWatched` sent another `Refresh` after 0.20–0.21 seconds.
The original test expected no automatic RPC. A localhost server recorded
the call without opening Kodi.

On plugin.video.elementum `3cf7100`,
`test_refresh_dispatches_without_visibility_check` confirmed that the Python
handler called `xbmc.executebuiltin("Container.Refresh")` once without
`getCondVisibility`. This [Kodi command](https://kodi.wiki/view/List_of_built-in_functions)
refreshes the current list. The two tests verified each leg separately.
The refresh test and flake8 passed at `70db338` without handler changes.

The first experiment at `1f2bddb` saved progress without forcing a refresh.
Replacing `f05179f` with `f671040` restored the original 200 ms delay.
The two projects then moved automatic refresh scheduling into the add-on
service. This superseded the proposal to remove automatic refresh entirely.

## Deferred refresh, 19 December 2026

| Historical revision | Scope | Before the fix |
| --- | --- | --- |
| Elementum `11728f7` | Go client against a local RPC server | 46 tests passed. All three refresh cases failed because the client always sent an immediate refresh. |
| Add-on `d31880d` | Queue, overlapping loads, busy Kodi, directory changes and navigation exceptions | 11 new tests failed and six existing tests passed. Methods and load tracking were missing. |
| Add-on `66fd8e2` | Full-screen video, navigation before RPC arrival and original path forwarding | Three additional tests exposed the missing saved path after the first implementation. The bjsonrpc server test passed. |

Elementum `b86e62d` called `RefreshAfterPlayback` without a fixed delay.
Add-on `3bb9bd7` tracked active navigation runs by unique ID and reported
completion in `finally`. It saved the source directory for successfully
resolved videos and cancelled refreshes after navigation elsewhere.
Manual refresh remained immediate.

The service coalesces requests and checks playback, Kodi activity, dialogs
and the path every 250 ms. It requires two consecutive idle observations
of the same window. Requests expire after 60 seconds and stale load
registrations after 300 seconds. A long Up Next session may outlast a
pending request. The next stop creates another.

## Historical verification

- Linux with the pinned dependency passed 47 of 47 bittorrent tests.
  With local libtorrent-go, both bittorrent and xbmc passed.
  `TestPlaybackDirectoryRefresh` also passed ten consecutive runs.
- Linux with Python 3.13 passed all 31 add-on tests. Five warnings came
  from bundled bjsonrpc. Windows passed all 21 checks in
  `test_playback_refresh.py` and `test_view_memory.py`. The TCP test used
  the add-on's `navigation.py` client and bjsonrpc server on localhost
  with a simulated Kodi interface.

From the add-on root on Windows, both original targeted commands passed.
The `-c NUL` option bypasses the legacy `[pytest]` section in `setup.cfg`
that pytest 9.2.0 rejects. These commands exercise only the refresh tests.

~~~powershell
python -m pytest -c NUL -q tests/test_playback_refresh.py
python -m flake8 tests/test_playback_refresh.py
~~~

## Device checks still needed

Directory registration uses a bounded RPC timeout. Events may be missed,
the window may change before Kodi handles the command, and Trakt may
update later. Data version tracking was deferred. Older add-ons lack the
service safeguards.

No builds were installed on Tox3. Check ordinary stops, partial playback
with resume, episode completion with Up Next, slow lists and navigation
away. Correlate `GetDirectory`, completion of `navigation.py` and visible
watched and resume markers with directory caching enabled. The tests
neither establish re-entry into `GetDirectory` nor identify the cause of
SIGSEGV. They cannot confirm that Kodi no longer crashes.
