package desktop

import (
	"context"
	"errors"

	"nextshell.dev/v2/internal/model"
	"nextshell.dev/v2/internal/sshclient"
)

// manySlots is how many hosts of ConnectMany are being connected to at the same time.
const manySlots = 4

// ConnectMany connects to saved hosts in their order, manySlots at a time. Each ends as with Connect: a
// session, a failure, or nothing when CancelConnect gave it up, also while it waits for its turn.
//
// One question (host key, password, code) of these hosts is up at a time, and its host keeps its slot, so
// that the answer is used at once. A host that has to wait to ask leaves its slot, and its connection, to
// others meanwhile: an unanswered question takes one slot, never all.
func (p *Platform) ConnectMany(cs []model.Connection) {
	ats := make([]*connectAttempt, len(cs))
	for i, c := range cs {
		ats[i] = p.beginAttempt(c.ID)
	}
	p.launch(func() {
		for i, c := range cs {
			h := &manyHost{p: p, name: c.Name}
			if h.name == c.Host {
				h.name = "" // the question says the address anyway
			}
			if h.takeSlot(ats[i].ctx) != nil {
				p.endAttempt(ats[i])
				continue
			}
			run := func() {
				defer h.leave()
				p.runAttempt(ats[i], c, func(ctx context.Context) error {
					return p.connectContext(context.WithValue(ctx, manyKey{}, h), c, "")
				})
			}
			if !p.launch(run) { // quitting
				h.leave()
				p.endAttempt(ats[i])
			}
		}
	})
}

// manyHost is what one host of ConnectMany holds. Only the goroutine connecting to it uses it: the questions
// of a handshake are asked while that one waits.
type manyHost struct {
	p            *Platform
	name         string
	slot, asking bool
	dialing      bool // a question now comes out of a handshake
	later        bool // the handshake was given up, because another host's question is up
}

type manyKey struct{}

func manyFrom(ctx context.Context) *manyHost {
	h, _ := ctx.Value(manyKey{}).(*manyHost)
	return h
}

var errAskLater = errors.New("another host's question is up")

// take puts a token in slot, waiting for room until ctx ends.
func take(ctx context.Context, slot chan struct{}) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	select {
	case slot <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (h *manyHost) takeSlot(ctx context.Context) error {
	e := take(ctx, h.p.manySlots)
	h.slot = e == nil
	return e
}
func (h *manyHost) leaveSlot() {
	if h.slot {
		h.slot = false
		<-h.p.manySlots
	}
}

// ask takes the turn to ask a question, until answered: after the login, or once a password is saved. Out of a handshake it does not wait for it: the server would drop the
// connection in the meantime, and dial makes a new one when the turn has come.
func (h *manyHost) ask(ctx context.Context) error {
	if h.asking {
		return nil
	}
	select {
	case h.p.manyAsking <- struct{}{}:
		h.asking = true
		return nil
	default:
	}
	if h.dialing {
		h.later = true
		return errAskLater
	}
	return h.waitToAsk(ctx)
}
func (h *manyHost) waitToAsk(ctx context.Context) error {
	h.leaveSlot()
	if e := take(ctx, h.p.manyAsking); e != nil {
		return e
	}
	h.asking = true
	return h.takeSlot(ctx)
}

// answered gives the turn to ask to the next host.
func (h *manyHost) answered() {
	if h.asking {
		h.asking = false
		<-h.p.manyAsking
	}
}
func (h *manyHost) leave() { h.answered(); h.leaveSlot() }

// dial is dialOnce, for a host of ConnectMany again when its question had to wait. It keeps the turn to ask
// until the login is over: a second question (a code after the password) must not start it over.
func (p *Platform) dial(ctx context.Context, o sshclient.Options) (*sshclient.Session, error) {
	h := manyFrom(ctx)
	if h == nil {
		return p.dialOnce(ctx, o)
	}
	h.dialing = true
	defer func() { h.dialing = false; h.answered() }()
	s, e := p.dialOnce(ctx, o)
	if e != nil && h.later {
		h.later = false
		if e := h.waitToAsk(ctx); e != nil {
			return nil, e
		}
		return p.dialOnce(ctx, o)
	}
	return s, e
}
