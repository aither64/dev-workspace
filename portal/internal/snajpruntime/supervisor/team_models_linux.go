package supervisor

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/providerconfig"
)

// ReadTeamModels uses the immutable package for this owner. An older
// package without an offer still uses the original launch rows.
func ReadTeamModels(app string) (providerconfig.TeamModels, error) {
	// Only immutable store packages can supply additional choices.
	if !storePattern.MatchString(app) {
		return nil, nil
	}
	data, err := readUpdateFile(app, "snajpagent-team-models.json", workerConfigLimit)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return providerconfig.ParseTeamModels(data)
}

// The request always binds the creation config. Only qualified Team owners
// get a separate native config, deterministically derived from that input.
func teamConfig(app string, request WorkerRequest, original []byte) ([]byte, error) {
	if !(request.FixedPrimarySelection || request.IRCStartupPeer) || !(request.NativeDirect || request.NativeTeamFallback) {
		return original, nil
	}
	rows, err := ReadTeamModels(app)
	if err != nil {
		return nil, err
	}
	return rows.Expand(original)
}

func TeamConfigPath(directory, id string) string {
	return filepath.Join(directory, "config-"+id+"-models.ini")
}
