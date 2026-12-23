//go:build !linux

package main

import "errors"

func handleSnajpagentStart([]string) error {
	return errors.New("managed Snajpagent start requires Linux")
}
