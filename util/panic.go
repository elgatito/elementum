package util

import "runtime/debug"

// LogPanic is for defer in a goroutine: outside of a request's own one a panic stops the whole program.
func LogPanic(what string) {
	if r := recover(); r != nil {
		log.Errorf("%s: %v\n%s", what, r, debug.Stack())
	}
}
