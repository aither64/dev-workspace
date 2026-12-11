//go:build !linux

package main

import "errors"

func handleSnajpagentRuntime([]string) error {
	return errors.New("managed snajpagent supervisor requires Linux")
}
