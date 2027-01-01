package gateway

import (
	"log/slog"
	"math"
	"time"

	"llmgw/internal/chat"
	"llmgw/internal/clock"
	"llmgw/internal/gwerr"
)

// progressLogInterval is how often work without output is logged.
const progressLogInterval = 30 * time.Second

// progress tracks what upstream reports while it has no output to deliver: it
// is processing the prompt, or generating a tool call it withholds until
// complete. The log then tells a long request from a stall.
type progress struct {
	clock clock.Clock
	log   *slog.Logger

	tokens    int                 // generated since the last delivered output
	processed chat.PromptProgress // latest advance; zero once output arrived
	first     int                 // tokens at start (they predate it)
	start     time.Time           // first report of this phase
	last      time.Time           // latest report that showed progress
	logged    time.Time           // last log line (or start)
}

// add records n more undelivered tokens.
func (p *progress) add(n int) {
	p.processed = chat.PromptProgress{} // generating: the prompt is done
	begin := p.tokens == 0
	p.tokens += n
	p.report(begin, n, "upstream is generating output it has not delivered yet")
}

// advances tells whether a prompt processing report shows new work.
func (p *progress) advances(pp *chat.PromptProgress) bool {
	return pp.Processed > p.processed.Processed
}

// prompt records a prompt processing report that advanced.
func (p *progress) prompt(pp *chat.PromptProgress) {
	begin := p.processed.Total == 0
	p.processed = *pp
	p.report(begin, pp.Processed, "upstream is processing the prompt")
}

func (p *progress) report(begin bool, first int, msg string) {
	now := p.clock.Now()
	if begin {
		p.first, p.start, p.logged = first, now, now
	}
	p.last = now
	if now.Sub(p.logged) >= progressLogInterval {
		p.logged = now
		p.log.Info(msg, p.attrs()...)
	}
}

// delivered is called when output arrived: nothing is withheld any more.
func (p *progress) delivered() { p.tokens, p.processed = 0, chat.PromptProgress{} }

// failed logs an attempt that ended while upstream was working without output.
func (p *progress) failed(err *gwerr.Error) {
	msg := "upstream attempt failed with undelivered output"
	switch {
	case p.processed.Total > 0:
		msg = "upstream attempt failed while processing the prompt"
	case p.tokens == 0:
		return
	}
	p.log.Warn(msg, append(p.attrs(),
		"since_last_receive_s", round1(p.clock.Now().Sub(p.last).Seconds()), "err", err.Message)...)
}

func (p *progress) attrs() []any {
	n := p.tokens
	if p.processed.Total > 0 {
		n = p.processed.Processed
	}
	rate := 0.0
	if d := p.last.Sub(p.start).Seconds(); d > 0 {
		rate = float64(n-p.first) / d
	}
	if p.processed.Total > 0 {
		return []any{"prompt_tokens_processed", n, "prompt_tokens_total", p.processed.Total, "tok_per_s", round1(rate)}
	}
	return []any{"undelivered_tokens", n, "tok_per_s", round1(rate)}
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }
