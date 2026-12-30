package exit

import (
	"context"
	"net/http"
	"os"
	"runtime/debug"
	"time"

	"github.com/elgatito/elementum/util/event"

	"github.com/op/go-logging"
)

const (
	// ExitCodeSuccess = exit code 0
	ExitCodeSuccess = 0
	// ExitCodeError = exit code 1
	ExitCodeError = 1
	// ExitCodeRestart = exit code 5
	ExitCodeRestart = 5
)

var (
	lastExitCode = -1

	IsShared = false

	Args string
	Code int

	Closer event.Event
	Server *http.Server

	// shutdownTimeout is how long open requests have to end
	shutdownTimeout = 5 * time.Second

	log = logging.MustGetLogger("exit")
)

func Reset() {
	lastExitCode = -1
	Args = ""
	Code = 0
	Closer.Clear()
}

func Exit(code int) {
	if code == ExitCodeSuccess && lastExitCode != -1 {
		code = lastExitCode
	}
	Code = code

	if Server != nil {
		// A paused video or the events of an open Web UI never end by themselves
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := Server.Shutdown(ctx); err != nil {
			Server.Close()
		}
	}

	if IsShared {
		return
	}

	os.Exit(Code)
}

func PanicCovered(err error) {
	panic(err)
}

func Panic(err error) {
	PanicWithCode(err, ExitCodeError)
}

func PanicWithCode(err error, code int) {
	lastExitCode = code

	log.Errorf("Panic: %s", err)
	log.Errorf("Stacktrace: \n" + string(debug.Stack()))

	Closer.Set()
}
