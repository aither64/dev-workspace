//go:build !linux

package main

import (
	"context"
	"errors"
)

var errCommunicationReportForwarder = errors.New("Run this command from the current Full team lead's command tool.")

func communicationSelectedForwarder(context.Context, communicationAdmissionOptions, string,
	string, string, string, string, string, string, string, string,
) (func() error, error) {
	return nil, errCommunicationReportForwarder
}
