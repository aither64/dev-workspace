package uploads

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
)

// PreviewSend validates a session selection without acquiring any claims.
// Dispatch claims and verifies the files again under the destination lock.
func (store *Store) PreviewSend(ctx context.Context, claim SendClaim) (string, error) {
	if !idPattern.MatchString(claim.Attempt) || len(claim.FileIDs) == 0 || store.ValidateInitialText(claim.Text) != nil {
		return "", ErrUploadCustody
	}
	lock, err := store.lockCatalog(ctx, true)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	data, err := store.readCatalog(true)
	if err != nil {
		return "", err
	}
	scope := data.Scopes[claim.ScopeID]
	if store.catalogUnconfirmed.Load() || scope.ID == "" || scope.Draft || scope.Deleted || scope.Slug != claim.Slug || scope.Thread != claim.Thread || scope.Epoch != claim.Epoch {
		return "", ErrUploadCustody
	}
	wire, _, err := store.prepareSubmission(&data, scope.ID, "send", claim.Attempt, claim.Text, claim.FileIDs, true)
	return wire, err
}

const steerMarker = "Attached file selection "

// Steer carries the ordinary local file references. Identify this exact
// submission so history can restore its caption and authorized download links.
func SteerPrompt(claim SendClaim) string {
	suffix := strings.TrimPrefix(claim.Wire, claim.Text)
	return strings.TrimSpace(claim.Text + "\n\n" + steerMarker + claim.ScopeID + "/" + claim.Attempt + "\n\n" + strings.TrimSpace(suffix))
}

// ParseSteerPrompt does not authorize file access. ReadHistoryClaims checks
// the ordered files, caption, session, conversation, epoch and original wire.
func ParseSteerPrompt(text string) (string, HistoryClaim, bool) {
	var claim HistoryClaim
	index := strings.LastIndex(text, "\n"+steerMarker) + 1
	if index == 0 && !strings.HasPrefix(text, steerMarker) {
		return text, claim, false
	}
	token, suffix, ok := strings.Cut(text[index+len(steerMarker):], "\n\n")
	scope, id, split := strings.Cut(token, "/")
	if !ok || !split || !idPattern.MatchString(scope) || !idPattern.MatchString(id) || !strings.HasPrefix(suffix, initialAttachmentHeading) {
		return text, claim, false
	}
	caption := strings.TrimSuffix(text[:index], "\n\n")
	var files []attachmentReference
	if json.Unmarshal([]byte(strings.TrimPrefix(suffix, initialAttachmentHeading)), &files) != nil || len(files) == 0 {
		return text, claim, false
	}
	claim = HistoryClaim{ScopeID: scope, Kind: "send", Attempt: id, TextSHA256: digestText(caption), Wire: attachmentWire(caption, files)}
	for _, file := range files {
		claim.FileIDs = append(claim.FileIDs, filepath.Base(filepath.Dir(file.Path)))
	}
	return caption, claim, true
}
