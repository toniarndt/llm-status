// Package errlog logs an error only when it differs from the previous one, so a
// failure that repeats on every update writes one line instead of one per update.
package errlog

import "log"

// Logger remembers the last reported error. The zero value is ready to use.
type Logger struct {
	last string
}

// Report logs err when its message differs from the previous one. A nil err
// marks a recovery, so the same error is logged again if it comes back.
func (logger *Logger) Report(err error) {
	if err == nil {
		logger.last = ""
		return
	}
	if err.Error() == logger.last {
		return
	}
	logger.last = err.Error()
	log.Print(err)
}
