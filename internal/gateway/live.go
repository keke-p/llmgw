package gateway

import (
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"llmgw/internal/chat"
	"llmgw/internal/store"
	"llmgw/internal/timeouts"
)

// Phases of a request in progress (LiveRequest.Phase).
const (
	LiveStarting      = "starting"
	LiveQueueKey      = "queue_key"      // waiting for a slot of the virtual key
	LiveQueueProvider = "queue_provider" // waiting for a slot of the provider
	LiveConnecting    = "connecting"
	LiveWaiting       = "waiting" // sent; upstream loads the model or processes the prompt
	LivePrompt        = "prompt"  // upstream reports prompt processing progress
	LiveGenerating    = "generating"
	LiveFinishing     = "finishing" // the upstream connection is closed
)

const (
	livePromptRunes  = 300       // prompt excerpt in the list
	liveOutputRunes  = 200       // output excerpt in the list
	liveOutputBytes  = 32 * 1024 // output kept per kind (the newest part)
	liveKindContent  = "content"
	liveKindThinking = "reasoning"
	liveKindTool     = "tool_call"
)

// Live tracks the requests in progress, in memory only. The zero value is
// ready to use.
type Live struct {
	mu      sync.Mutex
	lastID  int64
	entries map[int64]*liveEntry
}

// LiveRequest is a snapshot of one request in progress. Prompt and output are
// only present for keys whose log mode stores bodies.
type LiveRequest struct {
	ID            int64       `json:"id"`
	StartedAt     time.Time   `json:"started_at"`
	ElapsedMS     int64       `json:"elapsed_ms"`
	KeyID         int64       `json:"key_id"`
	KeyName       string      `json:"key_name"`
	Alias         string      `json:"alias"`
	Endpoint      string      `json:"endpoint"`
	InboundFormat chat.Format `json:"inbound_format"`
	Stream        bool        `json:"stream"`
	ClientIP      string      `json:"client_ip"`
	UserAgent     string      `json:"user_agent"`
	SessionID     string      `json:"session_id"`

	BodyHidden   bool   `json:"body_hidden"` // the key's log mode excludes bodies
	Prompt       string `json:"prompt"`      // excerpt of the last user message
	MessageCount int    `json:"message_count"`

	// Target being tried or queued for (0 / empty before the first one).
	ProviderID    int64  `json:"provider_id"`
	ProviderName  string `json:"provider"`
	UpstreamModel string `json:"upstream_model"`
	Target        int    `json:"target"` // 1 = the alias's first target

	Phase   string `json:"phase"`
	PhaseMS int64  `json:"phase_ms"`
	// QueuePosition is the place in the queue (1 = next; 0 = not queued).
	QueuePosition int `json:"queue_position"`
	// SilentMS is how long the timer of the phase has been running and
	// TimeoutMS when it fires (0 = never). While the prompt is processed or
	// output is generated, every sign of life restarts it.
	SilentMS  int64 `json:"silent_ms"`
	TimeoutMS int64 `json:"timeout_ms"`
	// RunMS is the time since the request first got its slots, which
	// max_duration limits (MaxDurationMS, 0 = unlimited).
	RunMS         int64 `json:"run_ms"`
	MaxDurationMS int64 `json:"max_duration_ms"`

	PromptProgress *chat.PromptProgress `json:"prompt_progress"`
	// Tokens is an estimate: upstream chunks with output, or the exact count
	// where upstream reports it. Undelivered is the part upstream withholds.
	Tokens      int     `json:"tokens"`
	Undelivered int     `json:"undelivered_tokens"`
	TokPerS     float64 `json:"tok_per_s"`
	OutputKind  string  `json:"output_kind"` // content | reasoning | tool_call | ""
	Output      string  `json:"output"`      // the newest part
}

// LiveDetail adds the output so far. Each text is cut to its newest part.
type LiveDetail struct {
	LiveRequest
	Reasoning string `json:"reasoning"`
	Content   string `json:"content"`
	ToolCalls string `json:"tool_calls"`
	Truncated bool   `json:"output_truncated"`
}

// liveEntry is the mutable state of a request. live.mu guards it.
type liveEntry struct {
	live    *Live
	info    LiveRequest
	body    []byte // client request (nil when hidden)
	queueNo int64  // order of joining the queue

	startedAt, phaseAt, signAt time.Time // request, phase, last sign of life
	timeout, idle              time.Duration
	runAt                      time.Time // start of max_duration (zero = not running or not limited)
	maxDuration                time.Duration

	firstAt, lastAt              time.Time // generated tokens
	firstTokens                  int
	reasoning, content, toolCall tail
	openTool                     int // index+1 of the tool call being written
}

// tail keeps the newest liveOutputBytes of a text.
type tail struct {
	b   []byte
	cut bool
}

func (t *tail) add(s string) {
	t.b = append(t.b, s...)
	if len(t.b) > 2*liveOutputBytes {
		t.b = append(t.b[:0], t.b[len(t.b)-liveOutputBytes:]...)
		t.cut = true
	}
}

func (t *tail) last(n int) string {
	b := t.b
	if len(b) > n {
		b = b[len(b)-n:]
	}
	for len(b) > 0 && !utf8.RuneStart(b[0]) {
		b = b[1:]
	}
	return string(b)
}

func lastRunes(s string, n int) string {
	i := len(s)
	for ; i > 0 && n > 0; n-- {
		_, size := utf8.DecodeLastRuneInString(s[:i])
		i -= size
	}
	return s[i:]
}

func firstRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i] + "…"
		}
		n--
	}
	return s
}

// promptExcerpt returns the last text the user wrote. Agents end most requests
// with tool results, which say little about what is being worked on.
func promptExcerpt(r *chat.Request) string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role != "user" {
			continue
		}
		if s := strings.TrimSpace(r.Messages[i].Text()); s != "" {
			return firstRunes(s, livePromptRunes)
		}
	}
	return firstRunes(strings.TrimSpace(r.Prompt), livePromptRunes)
}

// begin registers a request. The caller must call end.
func (l *Live) begin(rec *Record, prompt string, messages int) *liveEntry {
	e := &liveEntry{live: l, startedAt: rec.CreatedAt, phaseAt: rec.CreatedAt, signAt: rec.CreatedAt}
	e.info = LiveRequest{StartedAt: rec.CreatedAt, KeyID: rec.KeyID, KeyName: rec.KeyName, Alias: rec.Alias,
		Endpoint: rec.Endpoint, InboundFormat: rec.InboundFormat, Stream: rec.Stream, ClientIP: rec.ClientIP,
		UserAgent: rec.UserAgent, SessionID: rec.SessionID, MessageCount: messages, Phase: LiveStarting}
	if rec.LogMode == store.LogFull {
		e.info.Prompt, e.body = prompt, rec.RequestBody
	} else {
		e.info.BodyHidden = true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = map[int64]*liveEntry{}
	}
	// Time-based, so that an ID is not reused after a restart.
	l.lastID = max(l.lastID+1, rec.CreatedAt.UnixMilli())
	e.info.ID = l.lastID
	l.entries[e.info.ID] = e
	return e
}

func (e *liveEntry) end() {
	e.live.mu.Lock()
	defer e.live.mu.Unlock()
	delete(e.live.entries, e.info.ID)
}

func (e *liveEntry) setPhase(phase string, now time.Time, timeout time.Duration) {
	e.info.Phase, e.phaseAt, e.signAt, e.timeout = phase, now, now, timeout
}

func (e *liveEntry) setTarget(t store.Target, n int) {
	e.info.ProviderID, e.info.ProviderName, e.info.UpstreamModel, e.info.Target = t.Provider.ID, t.Provider.Name, t.UpstreamModel, n
}

// queueKey: the request is about to wait for a slot of its key.
func (e *liveEntry) queueKey(now time.Time, timeout time.Duration) {
	e.live.mu.Lock()
	defer e.live.mu.Unlock()
	e.enqueue(LiveQueueKey, now, timeout)
}

// queueProvider: the request is about to wait for a slot of target n.
func (e *liveEntry) queueProvider(t store.Target, n int, now time.Time, timeout time.Duration) {
	e.live.mu.Lock()
	defer e.live.mu.Unlock()
	e.setTarget(t, n)
	e.enqueue(LiveQueueProvider, now, timeout)
}

func (e *liveEntry) enqueue(phase string, now time.Time, timeout time.Duration) {
	e.live.lastID++ // any increasing number orders the queue
	e.queueNo = e.live.lastID
	e.setPhase(phase, now, timeout)
}

// running: queueing is over and max_duration starts.
func (e *liveEntry) running(now time.Time, maxDuration time.Duration) {
	e.live.mu.Lock()
	defer e.live.mu.Unlock()
	e.runAt, e.maxDuration = now, maxDuration
}

// attempt: target n is being tried. Output of an earlier attempt is dropped.
func (e *liveEntry) attempt(t store.Target, n int, now time.Time, eff timeouts.Effective) {
	e.live.mu.Lock()
	defer e.live.mu.Unlock()
	e.setTarget(t, n)
	e.setPhase(LiveConnecting, now, eff.Connect.D)
	e.idle = eff.Idle.D
	e.info.PromptProgress, e.info.Tokens, e.info.Undelivered, e.info.OutputKind = nil, 0, 0, ""
	e.reasoning, e.content, e.toolCall, e.openTool = tail{}, tail{}, tail{}, 0
	e.firstAt, e.lastAt = time.Time{}, time.Time{}
}

// sent: the request to target n was written to upstream. It is called from the
// transport, possibly late, so it only acts on the phase it ends.
func (e *liveEntry) sent(n int, now time.Time, ttft time.Duration) {
	e.live.mu.Lock()
	defer e.live.mu.Unlock()
	if e.info.Target == n && e.info.Phase == LiveConnecting {
		e.setPhase(LiveWaiting, now, ttft)
	}
}

// prompt: upstream got further through the prompt.
func (e *liveEntry) prompt(p chat.PromptProgress, now time.Time) {
	e.live.mu.Lock()
	defer e.live.mu.Unlock()
	if e.info.Phase != LivePrompt {
		e.setPhase(LivePrompt, now, e.idle)
	}
	e.signAt, e.info.PromptProgress = now, &p
}

// event records generated output, or tokens upstream still withholds.
func (e *liveEntry) event(ev *chat.Event, now time.Time) {
	e.live.mu.Lock()
	defer e.live.mu.Unlock()
	if e.info.Phase != LiveGenerating {
		e.setPhase(LiveGenerating, now, e.idle)
	}
	e.signAt = now
	if !ev.IsToken() && !ev.IsProgress() {
		return // end of generation
	}
	n := max(1, ev.Progress)
	if e.firstAt.IsZero() {
		e.firstAt, e.firstTokens = now, n
	}
	e.lastAt = now
	e.info.Tokens += n
	if !ev.IsToken() {
		e.info.Undelivered += n
		return
	}
	e.info.Undelivered = 0
	if ev.Reasoning != "" {
		e.info.OutputKind = liveKindThinking
	}
	if ev.Content != "" {
		e.info.OutputKind = liveKindContent
	}
	if len(ev.ToolCalls) > 0 {
		e.info.OutputKind = liveKindTool
	}
	if e.info.BodyHidden {
		return
	}
	e.reasoning.add(ev.Reasoning)
	e.content.add(ev.Content)
	for _, tc := range ev.ToolCalls {
		if e.openTool != tc.Index+1 {
			if e.openTool != 0 {
				e.toolCall.add("\n\n")
			}
			e.openTool = tc.Index + 1
		}
		if tc.Name != "" {
			e.toolCall.add(tc.Name + " ")
		}
		e.toolCall.add(tc.Arguments)
	}
}

// finishing: the upstream connection is closed and its slot is being released.
func (e *liveEntry) finishing(now time.Time) {
	e.live.mu.Lock()
	defer e.live.mu.Unlock()
	e.setPhase(LiveFinishing, now, 0)
}

// snapshot copies the state. Caller holds live.mu.
func (e *liveEntry) snapshot(now time.Time) LiveRequest {
	r := e.info
	r.ElapsedMS = now.Sub(e.startedAt).Milliseconds()
	r.PhaseMS = now.Sub(e.phaseAt).Milliseconds()
	r.SilentMS = now.Sub(e.signAt).Milliseconds()
	r.TimeoutMS = e.timeout.Milliseconds()
	if !e.runAt.IsZero() {
		r.RunMS, r.MaxDurationMS = now.Sub(e.runAt).Milliseconds(), e.maxDuration.Milliseconds()
	}
	if d := e.lastAt.Sub(e.firstAt).Seconds(); d > 0 {
		r.TokPerS = round1(float64(r.Tokens-e.firstTokens) / d)
	}
	var out *tail
	switch r.OutputKind {
	case liveKindThinking:
		out = &e.reasoning
	case liveKindContent:
		out = &e.content
	case liveKindTool:
		out = &e.toolCall
	default:
		return r
	}
	r.Output = lastRunes(out.last(liveOutputRunes*utf8.UTFMax), liveOutputRunes)
	return r
}

// Snapshot returns the requests in progress, oldest first.
func (l *Live) Snapshot(now time.Time) []LiveRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	queued := []*liveEntry{}
	out := make([]LiveRequest, 0, len(l.entries))
	for _, e := range l.entries {
		if e.info.Phase == LiveQueueKey || e.info.Phase == LiveQueueProvider {
			queued = append(queued, e)
		}
	}
	// Slots are handed out first in, first out, per key or provider.
	sort.Slice(queued, func(i, j int) bool { return queued[i].queueNo < queued[j].queueNo })
	type queue struct {
		phase string
		id    int64
	}
	length, place := map[queue]int{}, map[int64]int{}
	for _, e := range queued {
		q := queue{e.info.Phase, e.info.ProviderID}
		if e.info.Phase == LiveQueueKey {
			q.id = e.info.KeyID
		}
		length[q]++
		place[e.info.ID] = length[q]
	}
	for id, e := range l.entries {
		r := e.snapshot(now)
		r.QueuePosition = place[id]
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Detail returns one request in progress with its output so far.
func (l *Live) Detail(id int64, now time.Time) (LiveDetail, bool) {
	for _, r := range l.Snapshot(now) {
		if r.ID != id {
			continue
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		e := l.entries[id]
		if e == nil {
			return LiveDetail{}, false
		}
		cut := func(t *tail) bool { return t.cut || len(t.b) > liveOutputBytes }
		return LiveDetail{LiveRequest: r, Reasoning: e.reasoning.last(liveOutputBytes),
			Content: e.content.last(liveOutputBytes), ToolCalls: e.toolCall.last(liveOutputBytes),
			Truncated: cut(&e.reasoning) || cut(&e.content) || cut(&e.toolCall)}, true
	}
	return LiveDetail{}, false
}

// RequestBody returns the client's request body. It is nil when the key's log
// mode excludes bodies.
func (l *Live) RequestBody(id int64) (body []byte, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[id]
	if e == nil {
		return nil, false
	}
	return e.body, true
}
