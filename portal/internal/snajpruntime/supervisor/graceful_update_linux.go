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
// The ordered source list must match the installed host policy.
type GracefulUpdateMarker struct {
	Primary string
	Sources []string
	Reader  string
}

// ReadGracefulUpdateMarker checks the legacy pair or current primary in the
// selected immutable app. Callers independently check the source and reader.
func ReadGracefulUpdateMarker(app string) (GracefulUpdateMarker, error) {
	data, err := readUpdateFile(app, "snajpagent-update.json", gracefulUpdateMarkerLimit)
	if err != nil {
		return GracefulUpdateMarker{}, err
	}
	return decodeGracefulUpdateMarker(data, app)
}

func readUpdateFile(app, name string, limit int64) ([]byte, error) {
	if !storePattern.MatchString(app) || !validPath(app) {
		return nil, ErrIdentity
	}
	path := filepath.Join(app, "share", "dev-workspace", name)
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	stat, owned := info.Sys().(*syscall.Stat_t)
	if !owned || stat.Uid != 0 || info.Mode() != 0o444 || info.Size() > limit {
		return nil, ErrIdentity
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrIdentity
	}
	return data, nil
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
	fields := map[string]any{"schema": &schema, "sources": &marker.Sources, "reader": &marker.Reader, "primary": &marker.Primary}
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
	_, missingPrimary := fields["primary"]
	if schema == 2 && missingPrimary {
		delete(fields, "primary")
	} else if schema != 3 || !storePattern.MatchString(marker.Primary) || !validPath(marker.Primary) || marker.Primary == app {
		return GracefulUpdateMarker{}, ErrIdentity
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || len(fields) != 0 {
		return GracefulUpdateMarker{}, ErrIdentity
	}
	if _, err := decoder.Token(); err != io.EOF {
		return GracefulUpdateMarker{}, ErrIdentity
	}
	readerRoot, readerPath := strings.CutSuffix(marker.Reader, "/bin/snajpagent")
	if !readerPath || !storePattern.MatchString(readerRoot) || !validPath(marker.Reader) ||
		readerRoot == app || readerRoot == marker.Primary || len(marker.Sources) == 0 || len(marker.Sources) > 32 || schema == 2 && len(marker.Sources) != 1 {
		return GracefulUpdateMarker{}, ErrIdentity
	}
	seen := map[string]bool{app: true, readerRoot: true, marker.Primary: true}
	for _, source := range marker.Sources {
		if !storePattern.MatchString(source) || !validPath(source) || seen[source] {
			return GracefulUpdateMarker{}, ErrIdentity
		}
		seen[source] = true
	}
	return marker, nil
}
