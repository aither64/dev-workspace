package piruntime

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"golang.org/x/sys/unix"
)

const subscriptionAccountDomain = "dev-workspace/pi-subscription-account/v1\x00"
const subscriptionAccessLimit = 32768

var subscriptionJWTPart = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
var subscriptionAccountID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func ValidSubscriptionAccountProof(proof string) bool {
	return hexPattern.MatchString(proof)
}

// SubscriptionAccountProof derives the account binding from the canonical
// store's access token. The live worker independently checks authenticated
// capability and the credential it uses on the wire.
func SubscriptionAccountProof(access []byte) (string, error) {
	if len(access) > subscriptionAccessLimit {
		return "", ErrScope
	}
	parts := bytes.SplitN(access, []byte{'.'}, 4)
	if len(parts) != 3 {
		return "", ErrScope
	}
	for _, part := range parts {
		if !subscriptionJWTPart.Match(part) {
			return "", ErrScope
		}
	}
	encoding := base64.RawURLEncoding.Strict()
	decoded := make([]byte, encoding.DecodedLen(len(parts[1])))
	defer clear(decoded)
	n, err := encoding.Decode(decoded, parts[1])
	if err != nil {
		return "", ErrScope
	}
	var claims map[string]json.RawMessage
	if strictDecode(decoded[:n], &claims, subscriptionAccessLimit) != nil {
		return "", ErrScope
	}
	defer clearSubscriptionClaims(claims)
	var auth map[string]json.RawMessage
	if json.Unmarshal(claims["https://api.openai.com/auth"], &auth) != nil {
		return "", ErrScope
	}
	defer clearSubscriptionClaims(auth)
	var account string
	if json.Unmarshal(auth["chatgpt_account_id"], &account) != nil || !subscriptionAccountID.MatchString(account) {
		return "", ErrScope
	}
	digest := sha256.Sum256([]byte(subscriptionAccountDomain + account))
	return hex.EncodeToString(digest[:]), nil
}

func clearSubscriptionClaims(claims map[string]json.RawMessage) {
	for _, raw := range claims {
		clear(raw)
	}
}

func (start StartRequest) subscriptionProofValid() bool {
	return start.SubscriptionAccountProof == "" || start.DirectSubscription && ValidSubscriptionAccountProof(start.SubscriptionAccountProof)
}

func (start StartRequest) requireSubscriptionProof() error {
	if !start.subscriptionProofValid() || start.DirectSubscription && start.SubscriptionAccountProof == "" {
		return ErrHeld
	}
	return nil
}

func sameSubscriptionStart(previous, next StartRequest) bool {
	return previous.DirectSubscription == next.DirectSubscription && previous.SubscriptionAccountProof == next.SubscriptionAccountProof
}

// ReadSubscriptionAccountProof reads the canonical OAuth slot without refreshing it.
func ReadSubscriptionAccountProof(directory string) (string, error) {
	refused := ErrUnavailable
	if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || !validString(directory) {
		return "", refused
	}
	canonical, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return "", refused
	}
	dir, err := unix.Open(canonical, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
	if err != nil {
		return "", refused
	}
	defer unix.Close(dir)
	var info unix.Stat_t
	if unix.Fstat(dir, &info) != nil || info.Mode&0777 != 0700 || info.Uid != uint32(os.Geteuid()) {
		return "", refused
	}
	fd, err := unix.Openat(dir, "auth.json", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", refused
	}
	file := os.NewFile(uintptr(fd), "Pi enrollment")
	defer file.Close()
	const maximum = 1 << 20
	if unix.Fstat(fd, &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&0077 != 0 || info.Uid != uint32(os.Geteuid()) || info.Size > maximum {
		return "", refused
	}
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	defer clear(data)
	var stored map[string]json.RawMessage
	if err != nil || len(data) > maximum || strictDecode(data, &stored, maximum) != nil {
		return "", refused
	}
	defer clearSubscriptionClaims(stored)
	var credential map[string]json.RawMessage
	if json.Unmarshal(stored["openai-codex"], &credential) != nil {
		return "", refused
	}
	defer clearSubscriptionClaims(credential)
	var expires int64
	if string(credential["type"]) != `"oauth"` || !storedOAuthToken(credential["refresh"]) ||
		json.Unmarshal(credential["expires"], &expires) != nil || expires <= 0 {
		return "", refused
	}
	var access string
	if json.Unmarshal(credential["access"], &access) != nil {
		return "", refused
	}
	accessBytes := []byte(access)
	defer clear(accessBytes)
	proof, err := SubscriptionAccountProof(accessBytes)
	if err != nil {
		return "", refused
	}
	return proof, nil
}

func storedOAuthToken(value json.RawMessage) bool {
	return len(value) > 2 && value[0] == '"' && value[len(value)-1] == '"'
}

func (m *Manager) checkSubscriptionExecution(start StartRequest) error {
	if err := start.requireSubscriptionProof(); err != nil {
		return err
	}
	if !start.DirectSubscription {
		return nil
	}
	if !filepath.IsAbs(start.AppStorePath) || filepath.Clean(start.AppStorePath) != start.AppStorePath {
		return ErrScope
	}
	if version, err := ReadInitialProviderSelectionVersion(start.AppStorePath); err != nil || version != 2 {
		return ErrHeld
	}
	actual, err := ReadSubscriptionAccountProof(m.config.AuthDirectory)
	if err != nil || actual != start.SubscriptionAccountProof {
		return ErrHeld
	}
	return nil
}
