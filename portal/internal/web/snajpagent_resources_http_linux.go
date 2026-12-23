package web

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aither64/dev-workspace/portal/internal/snajpruntime"
	"github.com/aither64/dev-workspace/portal/internal/snajpruntime/sessionlaunch"
)

const (
	snajpagentResourceTTL        = 2 * time.Second
	snajpagentResourceMaxWaiters = 8
)

var errSnajpagentResourceAudience = errors.New("resource audience changed")

type snajpagentResourceFlight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters [snajpagentResourceMaxWaiters]context.Context
	custody sessionlaunch.LeadCustody
	result  snajpagentResourceObservation
	err     error
}

// One flight and one sample belong to the lifetime of the existing history
// grant. The sample never carries an admission or extends its own freshness.
type snajpagentResourceGrant struct {
	mu      sync.Mutex
	flight  *snajpagentResourceFlight
	sample  *snajpagentResourceSample
	expires time.Time
}

func (g *snajpagentResourceGrant) read(ctx, grantCtx context.Context, custody sessionlaunch.LeadCustody,
	load func(context.Context, *snajpagentResourceSample, bool) (snajpagentResourceObservation, error),
) (snajpagentResourceObservation, error) {
	g.mu.Lock()
	var zero snajpagentResourceObservation
	if ctx.Err() != nil || grantCtx.Err() != nil {
		g.mu.Unlock()
		return zero, sessionlaunch.ErrHeld
	}
	flight := g.flight
	if flight == nil {
		flightCtx, cancel := context.WithTimeout(grantCtx, snajpagentResourceTimeout)
		flight = &snajpagentResourceFlight{
			done: make(chan struct{}), cancel: cancel, custody: custody,
		}
		g.flight = flight
		sample := g.sample
		warm := sample != nil && time.Now().Before(g.expires)
		go func() {
			defer cancel()
			result, err := load(flightCtx, sample, warm)
			g.mu.Lock()
			defer g.mu.Unlock()
			// A proved source change invalidates even the historical sample
			// if the final waiter has already canceled.
			if errors.Is(err, errSnajpagentResourceSource) {
				g.sample = nil
				g.expires = time.Time{}
			}
			switch {
			case flightCtx.Err() != nil || !flight.hasWaiter():
				err = sessionlaunch.ErrHeld
			case err == nil && !result.historical && !warm:
				g.sample = &result.sample
				g.expires = time.Now().Add(snajpagentResourceTTL)
			}
			flight.result, flight.err = result, err
			g.flight = nil
			close(flight.done)
		}()
	} else if !reflect.DeepEqual(flight.custody, custody) {
		g.mu.Unlock()
		return zero, errSnajpagentResourceAudience
	} else if !flight.hasWaiter() {
		g.mu.Unlock()
		return zero, sessionlaunch.ErrHeld
	}
	slot := slices.Index(flight.waiters[:], nil)
	if slot < 0 {
		g.mu.Unlock()
		return zero, sessionlaunch.ErrHeld
	}
	flight.waiters[slot] = ctx
	g.mu.Unlock()

	select {
	case <-flight.done:
		if ctx.Err() == nil && grantCtx.Err() == nil && flight.err == nil {
			return flight.result, nil
		}
		if flight.err != nil {
			return zero, flight.err
		}
	case <-ctx.Done():
		g.mu.Lock()
		flight.waiters[slot] = nil
		if !flight.hasWaiter() {
			flight.cancel()
		}
		g.mu.Unlock()
	}
	return zero, sessionlaunch.ErrHeld
}

// Checked under the grant mutex, including when a canceled caller has not
// yet reached its departure path.
func (f *snajpagentResourceFlight) hasWaiter() bool {
	for _, ctx := range f.waiters {
		if ctx != nil && ctx.Err() == nil {
			return true
		}
	}
	return false
}

// Called after the grant is canceled and removed from publication.
func (g *snajpagentResourceGrant) close() {
	g.mu.Lock()
	flight := g.flight
	g.sample = nil
	g.mu.Unlock()
	if flight != nil {
		<-flight.done
	}
}

func snajpagentResourceSection(query string) bool {
	// Inspect the key even when an extra or malformed parameter would make
	// ParseQuery discard the pair. Reserved requests have no ordinary fallback.
	for _, part := range strings.FieldsFunc(query, func(r rune) bool { return r == '&' || r == ';' }) {
		key, _, _ := strings.Cut(part, "=")
		if decoded, _ := url.QueryUnescape(key); decoded == "section" {
			return true
		}
	}
	return false
}

func (s *Server) dispatchSnajpagentResources(w http.ResponseWriter, req *http.Request, parts []string) bool {
	if parts[1] != "details" || !snajpagentResourceSection(req.URL.RawQuery) {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	runtime := s.snajpagentHistoryIssuer()
	slug := parts[0]
	values := req.Header.Values(snajpagentConversationScopeHeader)
	transport := snajpagentHistoryRequestTransport(w, req)
	section, _ := strings.CutPrefix(req.URL.RawQuery, "section=")
	if len(parts) != 2 || req.URL.EscapedPath() != "/api/sessions/"+slug+"/details" ||
		(section != "resources" && section != "clusters" && section != "reservations") || !s.snajpagentHistoryIngress(req) ||
		len(values) != 1 || !messageDigestPattern.MatchString(values[0]) || transport == nil ||
		runtime == nil || runtime.services.protected.resources == nil {
		http.NotFound(w, req)
		return true
	}
	s.snajpagentResources(req, transport, runtime, slug, values[0], section)
	return true
}

func (s *Server) snajpagentResources(req *http.Request, transport *snajpagentHistoryTransport,
	runtime *snajpagentHistoryRuntime, slug, header, section string,
) {
	scope := s.snajpagentHistoryScope(slug)
	grant, order := runtime.observedHistoryGrant(scope)
	ctx := req.Context()
	retired := func() {
		if transport.boundJSON(req.Context()) != nil {
			return
		}
		s.writeJSON(transport, http.StatusNotFound, map[string]string{
			"code": "conversation_scope_retired", "error": "Conversation backend is unavailable.",
		})
		transport.finish()
	}
	unavailable := func() {
		if transport.boundJSON(req.Context()) != nil {
			return
		}
		s.writeJSON(transport, http.StatusServiceUnavailable, struct{}{})
		transport.finish()
	}
	if grant == nil || grant.scope != header || grant.resources == nil {
		retired()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	stopServer := context.AfterFunc(s.operationContext, cancel)
	stopGrant := context.AfterFunc(grant.ctx, cancel)
	defer func() {
		stopGrant()
		stopServer()
		cancel()
	}()

	refuse := func(err error) {
		if req.Context().Err() != nil {
			return
		}
		if current, _ := runtime.observedHistoryGrant(scope); current != grant {
			retired()
			return
		}
		if ctx.Err() != nil {
			unavailable()
			return
		}
		switch {
		case errors.Is(err, errSnajpagentHistoryAuthority):
			runtime.clearHistoryGrants(order, false)
			retired()
		case errors.Is(err, errSnajpagentResourceAudience):
			runtime.retireHistoryGrant(grant)
			retired()
		default:
			unavailable()
		}
	}
	lead, err := s.openSnajpagentResourceLead(ctx, runtime, grant)
	if err != nil {
		refuse(err)
		return
	}
	custody := lead.custody
	var tracking *snajpagentResourceTracking
	if section != "resources" {
		tracking, err = openSnajpagentResourceTracking(lead)
	}
	lead.release()
	if err != nil {
		refuse(err)
		return
	}

	// Render display values before taking the publication lock. Every waiter
	// independently reacquires retained custody and holds it through the flush.
	var fragment bytes.Buffer
	response := map[string]any{"sessionBackend": string(snajpagentNewBackend), "conversationScope": grant.scope}
	if tracking == nil {
		observed, err := grant.resources.read(ctx, grant.ctx, custody,
			func(ctx context.Context, sample *snajpagentResourceSample, warm bool) (snajpagentResourceObservation, error) {
				return s.observeSnajpagentResources(ctx, runtime, grant, custody, sample, warm)
			})
		if err != nil {
			refuse(err)
			return
		}
		err = s.templates.ExecuteTemplate(&fragment, "session-resource-sample", snajpagentResourceDisplay(observed))
	} else {
		defer tracking.directory.Close()
		inventory, readErr := s.readSnajpagentResourceInventory(ctx, runtime, grant, custody, tracking.identity, section)
		if readErr != nil {
			refuse(readErr)
			return
		}
		response["section"], response["count"] = section, inventory.Count
		err = s.templates.ExecuteTemplate(&fragment, "resource-inventory-"+section, inventory)
	}
	if err != nil {
		unavailable()
		return
	}
	response["resourcesHTML"] = fragment.String()
	lead, err = s.openSnajpagentResourceLead(ctx, runtime, grant)
	if err != nil {
		refuse(err)
		return
	}
	defer lead.release()
	runtime.publication.RLock()
	if runtime.grants[scope] != grant || ctx.Err() != nil {
		runtime.publication.RUnlock()
		refuse(sessionlaunch.ErrHeld)
		return
	}
	verify := func(ctx context.Context) error {
		current, err := lead.reopen(ctx, scope)
		switch {
		case lead.authorityLost:
			order = runtime.nextGrant
			return errSnajpagentHistoryAuthority
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil || !reflect.DeepEqual(current, custody):
			return errSnajpagentResourceAudience
		case tracking != nil:
			return tracking.recheck(lead)
		default:
			return nil
		}
	}
	err = verify(ctx)
	if err == nil {
		err = transport.boundJSON(ctx)
	}
	if err != nil || ctx.Err() != nil {
		runtime.publication.RUnlock()
		refuse(err)
		return
	}
	defer runtime.publication.RUnlock()
	if tracking != nil {
		transport.checkPublication = verify
		defer transport.abortUnfinished()
	}
	s.writeJSON(transport, http.StatusOK, response)
	transport.finish()
}

func (s *Server) openSnajpagentResourceLead(ctx context.Context, runtime *snajpagentHistoryRuntime,
	grant *snajpagentHistoryGrant,
) (*snajpagentHistoryLead, error) {
	if runtime.services.protected.resources == nil || ctx.Err() != nil || grant.ctx.Err() != nil {
		return nil, sessionlaunch.ErrHeld
	}
	lead, err := s.openProtectedHistoryLead(ctx, grant.audience.receipt)
	if err != nil {
		if errors.Is(err, errSnajpagentHistoryAuthority) || errors.Is(err, errSnajpagentHistoryBusy) || ctx.Err() != nil {
			return nil, err
		}
		return nil, errSnajpagentResourceAudience
	}
	if lead.audience != grant.audience || lead.custody.Spec.Worker.ManagedNewV1 == "" {
		lead.release()
		return nil, errSnajpagentResourceAudience
	}
	return lead, nil
}

func (s *Server) observeSnajpagentResources(ctx context.Context, runtime *snajpagentHistoryRuntime,
	grant *snajpagentHistoryGrant, custody sessionlaunch.LeadCustody, sample *snajpagentResourceSample, warm bool,
) (snajpagentResourceObservation, error) {
	var zero snajpagentResourceObservation
	lead, err := s.openSnajpagentResourceLead(ctx, runtime, grant)
	if err != nil {
		return zero, err
	}
	defer lead.release()
	if !reflect.DeepEqual(lead.custody, custody) {
		return zero, errSnajpagentResourceAudience
	}
	var recheckErr error
	result, err := runtime.services.protected.resources.observe(ctx, custody, func(ctx context.Context) error {
		ctx = context.WithValue(ctx, snajpagentHistoryGrantKey{}, grant)
		if runtime.currentHistoryGrant(ctx) != grant {
			return sessionlaunch.ErrHeld
		}
		current, err := lead.reopen(ctx, grant.audience.receipt)
		if lead.authorityLost {
			recheckErr = errSnajpagentHistoryAuthority
		} else if ctx.Err() == nil && (err != nil || !reflect.DeepEqual(current, custody)) {
			recheckErr = errSnajpagentResourceAudience
		}
		return recheckErr
	}, sample, warm)
	if recheckErr != nil {
		return zero, recheckErr
	}
	return result, err
}

type snajpagentResourceRow struct {
	Name, Value, ExactBytes string
	Known, Partial          bool
}

type snajpagentResourceView struct {
	ObservedAt, Timestamp string
	Historical            bool
	Rows                  []snajpagentResourceRow
}

func snajpagentResourceDisplay(observed snajpagentResourceObservation) snajpagentResourceView {
	v := observed.sample.values
	timeUTC := v.ObservedAt.UTC()
	row := func(name string, m snajpruntime.Measurement) snajpagentResourceRow {
		return snajpagentResourceRow{
			Name: name, Value: strconv.FormatUint(m.Value, 10),
			Known: m.State != snajpruntime.MeasurementUnavailable, Partial: m.State == snajpruntime.MeasurementPartial,
		}
	}
	bytes := func(name string, m snajpruntime.Measurement) snajpagentResourceRow {
		result := row(name, m)
		if result.Known {
			result.ExactBytes, result.Value = result.Value, snajpagentResourceBytes(m.Value)
		}
		return result
	}
	cpu := row("CPU time", v.CPUUsageUsec)
	if v.CPUUsageUsec.Value <= uint64(math.MaxInt64/int64(time.Microsecond)) {
		cpu.Value = (time.Duration(v.CPUUsageUsec.Value) * time.Microsecond).String()
	} else {
		cpu.Value += " µs"
	}
	return snajpagentResourceView{
		ObservedAt: timeUTC.Format(time.RFC3339Nano), Timestamp: timeUTC.Format("2006-01-02 15:04:05 UTC"),
		Historical: observed.historical,
		Rows: []snajpagentResourceRow{
			cpu, bytes("Memory", v.MemoryBytes),
			row("Processes", v.Processes), row("Tasks (including threads)", v.PIDs),
			bytes("Read bytes", v.IO.ReadBytes), bytes("Write bytes", v.IO.WriteBytes),
			row("Read operations", v.IO.ReadOperations), row("Write operations", v.IO.WriteOperations),
			bytes("Allocated scratch", v.Scratch.AllocatedBytes), bytes("Logical scratch", v.Scratch.LogicalBytes),
		},
	}
}

func snajpagentResourceBytes(value uint64) string {
	if value < 1024 {
		return strconv.FormatUint(value, 10) + " B"
	}
	units := [...]string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	size, unit := float64(value), 0
	for size >= 1024 && unit < len(units)-1 {
		size /= 1024
		unit++
	}
	return strings.TrimSuffix(strconv.FormatFloat(size, 'f', 1, 64), ".0") + " " + units[unit]
}
