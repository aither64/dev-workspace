//go:build !linux

package main

import "errors"

func handleSnajpagentRestartUpdate([]string) error {
	return errors.New("managed Snajpagent restart update is unavailable")
}
