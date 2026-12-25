//go:build windows

package server

// closeDataToOtherUsers does nothing: Windows has no Unix permissions.
func closeDataToOtherUsers(paths ...string) {}
