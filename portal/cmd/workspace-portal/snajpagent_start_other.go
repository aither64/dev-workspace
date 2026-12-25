//go:build !linux

package main

import (
	"context"
	"errors"
)

func (b teamMCPBinding) lockPairedTasks(context.Context) (func(), error) {
	return nil, errors.New("paired tools require Linux")
}

func handleSnajpagentStart([]string) error {
	return errors.New("managed Snajpagent start requires Linux")
}
