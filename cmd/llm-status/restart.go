package main

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"
)

const replacedCheckInterval = 10 * time.Second

// exitWhenReplaced ends the process once its executable is gone. brew upgrade
// installs the new version and deletes the old one but leaves the running
// service alone; exiting with an error makes launchd (keep_alive
// successful_exit: false) start the new version through the opt symlink.
func exitWhenReplaced() {
	path, err := os.Executable()
	if err == nil {
		// os.Executable keeps the opt symlink, which brew points at the new version.
		path, err = filepath.EvalSymlinks(path)
	}
	if err != nil {
		log.Printf("find executable for upgrade check: %v", err)
		return
	}
	for range time.Tick(replacedCheckInterval) {
		if removed(path) {
			log.Printf("%s was removed by an upgrade; exiting so launchd starts the new version", path)
			os.Exit(1)
		}
	}
}

// removed reports whether nothing exists at path; other stat errors do not
// count, so a passing hiccup does not restart the app.
func removed(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}
