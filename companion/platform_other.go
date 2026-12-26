//go:build !windows

package main

import (
	"errors"
	"log"
)

// The companion is a Windows app. This only keeps the shared code building
// and testable elsewhere.

var errWindows = errors.New("the companion only works on Windows")

func devices() ([]device, error)                           { return nil, errWindows }
func play(string, chan struct{}, func() []int16) error     { return errWindows }
func capture(string, chan struct{}, func(s []int16)) error { return errWindows }
func openWindow(string, string)                            {}
func autostartEnabled() bool                               { return false }
func setAutostart(bool) error                              { return errWindows }
func fatal(err error)                                      { log.Fatal(err) }
