package gateway

import (
	"log/slog"
	"math"
	"time"

	"llmgw/internal/clock"
	"llmgw/internal/gwerr"
)

// progressLogInterval is how often undelivered generation is logged.
const progressLogInterval = 30 * time.Second

// progress tracks tokens upstream has generated but not delivered yet (a tool
// call being buffered), so that the log tells a long generation from a stall.
type progress struct {
	clock clock.Clock
	log   *slog.Logger

	tokens int       // generated since the last delivered output
	first  int       // tokens of the first chunk (they predate start)
	start  time.Time // first chunk received
	last   time.Time // latest chunk received
	logged time.Time // last log line (or start)
}

// add records n more undelivered tokens.
func (p *progress) add(n int) {
	now := p.clock.Now()
	if p.tokens == 0 {
		p.first, p.start, p.logged = n, now, now
	}
	p.tokens += n
	p.last = now
	if now.Sub(p.logged) >= progressLogInterval {
		p.logged = now
		p.log.Info("upstream is generating output it has not delivered yet", p.attrs()...)
	}
}

// delivered is called when output arrived: nothing is withheld any more.
func (p *progress) delivered() { p.tokens = 0 }

// failed logs an attempt that ended with undelivered tokens.
func (p *progress) failed(err *gwerr.Error) {
	if p.tokens == 0 {
		return
	}
	p.log.Warn("upstream attempt failed with undelivered output", append(p.attrs(),
		"since_last_receive_s", round1(p.clock.Now().Sub(p.last).Seconds()), "err", err.Message)...)
}

func (p *progress) attrs() []any {
	rate := 0.0
	if d := p.last.Sub(p.start).Seconds(); d > 0 {
		rate = float64(p.tokens-p.first) / d
	}
	return []any{"undelivered_tokens", p.tokens, "tok_per_s", round1(rate)}
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }
