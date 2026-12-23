package supervisor

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"
)

const gracefulUpdateMarkerLimit = 4096

// GracefulUpdateMarker is the qualification for an exact update-only target.
// The sole source must match the installed host policy.
type GracefulUpdateMarker struct {
	Sources []string
	Reader  string
}

// ReadGracefulUpdateMarker admits only the schema-2 qualification in the
// selected immutable app. Callers independently check the source and reader.
func ReadGracefulUpdateMarker(app string) (GracefulUpdateMarker, error) {
	if !storePattern.MatchString(app) || !validPath(app) {
		return GracefulUpdateMarker{}, ErrIdentity
	}
	path := filepath.Join(app, "share", "dev-workspace", "snajpagent-update.json")
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return GracefulUpdateMarker{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return GracefulUpdateMarker{}, err
	}
	stat, owned := info.Sys().(*syscall.Stat_t)
	if !owned || stat.Uid != 0 || info.Mode() != 0o444 || info.Size() > gracefulUpdateMarkerLimit {
		return GracefulUpdateMarker{}, ErrIdentity
	}
	data, err := io.ReadAll(io.LimitReader(file, gracefulUpdateMarkerLimit+1))
	if err != nil {
		return GracefulUpdateMarker{}, err
	}
	return decodeGracefulUpdateMarker(data, app)
}

func decodeGracefulUpdateMarker(data []byte, app string) (GracefulUpdateMarker, error) {
	var marker GracefulUpdateMarker
	var schema int
	if len(data) > gracefulUpdateMarkerLimit || !utf8.Valid(data) {
		return marker, ErrIdentity
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return marker, ErrIdentity
	}
	fields := map[string]any{"schema": &schema, "sources": &marker.Sources, "reader": &marker.Reader}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		field, found := fields[key]
		if err != nil || !ok || !found {
			return GracefulUpdateMarker{}, ErrIdentity
		}
		delete(fields, key)
		if err := decoder.Decode(field); err != nil {
			return GracefulUpdateMarker{}, ErrIdentity
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || len(fields) != 0 {
		return GracefulUpdateMarker{}, ErrIdentity
	}
	if _, err := decoder.Token(); err != io.EOF {
		return GracefulUpdateMarker{}, ErrIdentity
	}
	readerRoot, readerPath := strings.CutSuffix(marker.Reader, "/bin/snajpagent")
	if schema != 2 || !readerPath || !storePattern.MatchString(readerRoot) || !validPath(marker.Reader) ||
		readerRoot == app || len(marker.Sources) != 1 {
		return GracefulUpdateMarker{}, ErrIdentity
	}
	source := marker.Sources[0]
	if !storePattern.MatchString(source) || !validPath(source) || source == app || source == readerRoot {
		return GracefulUpdateMarker{}, ErrIdentity
	}
	return marker, nil
}
