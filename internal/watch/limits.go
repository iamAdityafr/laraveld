package watch

import (
	"errors"
	"fmt"
	"syscall"

	"github.com/fsnotify/fsnotify"
)

type limitHint struct {
	cause error
	hint  string
}

var limitHints = []limitHint{
	{
		cause: syscall.ENOSPC,
		hint: "out of inotify watches: raise fs.inotify.max_user_watches " +
			"(sudo sysctl fs.inotify.max_user_watches=524288)",
	},
	{
		cause: syscall.EMFILE,
		hint: "out of file descriptors: raise the open file limit (ulimit -n), " +
			"and on Linux fs.inotify.max_user_instances",
	},
	{
		cause: fsnotify.ErrEventOverflow,
		hint:  "event queue overflowed: raise fs.inotify.max_queued_events",
	},
}

func watchError(op, target string, err error) error {
	for _, l := range limitHints {
		if errors.Is(err, l.cause) {
			return fmt.Errorf("watch: %s %s: %s: %w", op, target, l.hint, err)
		}
	}

	return fmt.Errorf("watch: %s %s: %w", op, target, err)
}
