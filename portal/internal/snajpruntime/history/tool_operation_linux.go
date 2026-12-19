package history

import (
	"encoding/json"
	"math"
	"strings"
	"unicode/utf8"
)

type toolOperationDisplay struct {
	Command       *string   `json:"command,omitempty"`
	CommandPrefix *string   `json:"commandPrefix,omitempty"`
	TimeoutMS     *uint64   `json:"timeoutMs,omitempty"`
	YieldMS       *uint64   `json:"yieldMs,omitempty"`
	StdinAction   *string   `json:"stdinAction,omitempty"`
	StartLine     *uint64   `json:"startLine,omitempty"`
	EndLine       *uint64   `json:"endLine,omitempty"`
	FileName      *string   `json:"fileName,omitempty"`
	FileType      *string   `json:"fileType,omitempty"`
	Recursive     *bool     `json:"recursive,omitempty"`
	Limit         *uint64   `json:"limit,omitempty"`
	AddedFiles    *uint64   `json:"addedFiles,omitempty"`
	UpdatedFiles  *uint64   `json:"updatedFiles,omitempty"`
	DeletedFiles  *uint64   `json:"deletedFiles,omitempty"`
	Paths         *[]string `json:"paths,omitempty"`
}

func decodeToolOperation(raw json.RawMessage, name string) *toolOperationDisplay {
	fields := readHelperObject(raw)
	if len(fields) == 0 {
		return nil
	}
	var operation toolOperationDisplay
	valid := true
	switch name {
	case "exec_command":
		if raw := fields["command"]; raw != nil {
			var command string
			valid = utf8.Valid(raw) && fields.read("command", &command) && toolOperationText(command, false)
			delete(fields, "command")
			operation.Command = &command
		}
		operation.CommandPrefix = toolOperationEnum(fields, "command_prefix", &valid,
			"git status", "git diff", "go test", "rg", "sed")
		operation.TimeoutMS = toolOperationNumber(fields, "timeout_ms", &valid, 1, math.MaxUint32)
		operation.YieldMS = toolOperationNumber(fields, "yield_ms", &valid, 0, math.MaxUint32)
	case "write_stdin":
		operation.StdinAction = toolOperationEnum(fields, "stdin_action", &valid,
			"poll", "input", "close", "inputAndClose", "terminate")
		operation.YieldMS = toolOperationNumber(fields, "yield_ms", &valid, 0, math.MaxUint32)
	case "apply_patch":
		// Native PATCH_OP_MAX caps the declared operations in a single patch.
		const maxPatchOperations = 256
		operation.AddedFiles = toolOperationNumber(fields, "added_files", &valid, 0, maxPatchOperations)
		operation.UpdatedFiles = toolOperationNumber(fields, "updated_files", &valid, 0, maxPatchOperations)
		operation.DeletedFiles = toolOperationNumber(fields, "deleted_files", &valid, 0, maxPatchOperations)
		if operation.AddedFiles == nil || operation.UpdatedFiles == nil || operation.DeletedFiles == nil {
			return nil
		}
		total := *operation.AddedFiles + *operation.UpdatedFiles + *operation.DeletedFiles
		valid = valid && total > 0 && total <= maxPatchOperations
		operation.Paths = toolOperationPaths(fields, int(total), &valid)
	case "read_file", "edit_file", "list_files", "grep":
		operation.Paths = toolOperationPaths(fields, 1, &valid)
		operation.FileName = toolOperationEnum(fields, "file_name", &valid, "README.md", "go.mod", "flake.nix")
		operation.FileType = toolOperationEnum(fields, "file_type", &valid,
			"go", "markdown", "nix", "python", "javascript", "typescript", "c", "header", "json", "shell", "yaml", "toml", "text")
		valid = valid && (operation.FileName == nil || operation.FileType == nil)
		switch name {
		case "read_file":
			operation.StartLine = toolOperationNumber(fields, "start_line", &valid, 1, math.MaxInt32)
			operation.EndLine = toolOperationNumber(fields, "end_line", &valid, 1, math.MaxInt32)
			if operation.StartLine != nil && operation.EndLine != nil {
				valid = valid && *operation.StartLine <= *operation.EndLine
			}
		case "list_files", "grep":
			if fields["recursive"] != nil {
				var recursive bool
				valid = fields.read("recursive", &recursive) && valid
				delete(fields, "recursive")
				operation.Recursive = &recursive
			}
			operation.Limit = toolOperationNumber(fields, "limit", &valid, 1, 1000)
		}
	default:
		return nil
	}
	if !valid || len(fields) != 0 {
		return nil
	}
	return &operation
}

func toolOperationText(value string, path bool) bool {
	return value != "" && len(value) <= maxToolDetailsBytes && plainText(value) &&
		!strings.ContainsRune(value, '\r') && (!path || !strings.ContainsAny(value, "\n\t"))
}

func toolOperationPaths(fields helperFields, count int, valid *bool) *[]string {
	raw := fields["paths"]
	if raw == nil {
		return nil
	}
	var paths []string
	ok := utf8.Valid(raw) && fields.read("paths", &paths)
	delete(fields, "paths")
	if !ok || len(paths) != count || count == 0 || count > maxToolDetailsBytes {
		*valid = false
		return nil
	}
	for _, path := range paths {
		*valid = *valid && toolOperationText(path, true)
	}
	return &paths
}

func toolOperationNumber(fields helperFields, key string, valid *bool, min, max uint64) *uint64 {
	if fields[key] == nil {
		return nil
	}
	var number uint64
	ok := fields.read(key, &number)
	delete(fields, key)
	*valid = *valid && ok && number >= min && number <= max
	return &number
}

func toolOperationEnum(fields helperFields, key string, valid *bool, allowed ...string) *string {
	if fields[key] == nil {
		return nil
	}
	var value string
	ok := fields.read(key, &value)
	delete(fields, key)
	for _, choice := range allowed {
		if ok && value == choice {
			return &value
		}
	}
	*valid = false
	return nil
}
