package bittorrent

import "testing"

func TestReadWatchSample(t *testing.T) {
	for _, tc := range []struct {
		name, position, duration, rpcError string
		after, want                        fileStatus
	}{
		{"next episode with resume", "515", "1394.752", "", fileChanged, fileChanged},
		{"same duration", "1", "1393.536", "", fileChanged, fileChanged},
		{"TOX3 transition", "-0.028", "1394.752", "", fileChanged, fileChanged},
		{"path unavailable", "1", "1393.536", "", fileUnknown, fileUnknown},
		{"seek backwards", "1", "1393.536", "", fileCurrent, fileCurrent},
		{"rpc failure", "1", "1393.536", "stopped", fileCurrent, fileUnknown},
		{"missing position", "", "1393.536", "", fileCurrent, fileUnknown},
		{"negative", "-0.028", "1394.752", "", fileCurrent, fileUnknown},
		{"invalid", "NaN", "1393.536", "", fileCurrent, fileUnknown},
		{"no duration", "0", "0", "", fileCurrent, fileUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := fileCurrent
			sample, got := readWatchSample(func() map[string]string {
				status = tc.after
				return map[string]string{"watchedTime": tc.position, "videoDuration": tc.duration, "error": tc.rpcError}
			}, func() fileStatus { return status })
			if got != tc.want {
				t.Fatalf("status %v, want %v", got, tc.want)
			}
			if got == fileCurrent && sample != (watchSample{1, 1393.536}) {
				t.Fatalf("bad sample %+v", sample)
			}
		})
	}
}
