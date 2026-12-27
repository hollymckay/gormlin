package inputchannel

import "time"

const (
	maxPath      = 103               // Both Unix kernels must accept the name.
	pathOverhead = 27                // Two separators, prefix, ten digits and socket name.
	maxTickets   = 16                // Bound the map and expiry timers.
	life         = 120 * time.Second // Allow startup but retire leaked tickets.
	slots        = 8                 // Limit gathered text to eight MiB.
	pending      = 4                 // Unauthenticated peers may occupy only half the slots.
	admission    = 5 * time.Second   // Free silent connections.
	acceptWait   = time.Second       // Retry a failed accept without a busy loop.
	tokenSize    = 32                // Read only the fixed credential before granting.
	idle         = 60 * time.Second  // Release stalled producers.
	maxBytes     = 1 << 20           // Cap even a misconfigured sink.
	piece        = 16384             // Bound each read and UTF-8 check.
	streamLimit  = 300 * time.Second // Slow trickles cannot extend a grant.
	sinkLimit    = 30 * time.Second  // Report uncertainty without freeing live bytes.
	connectLimit = 5 * time.Second   // Bound dial and handshake together.
	grantLimit   = 5 * time.Second   // Bound the token exchange.
	answerLimit  = 35 * time.Second  // Allow the sink bound plus transport.
	maxTicket    = 224
	protocol     = "gormlin-input/1"
	pathText     = "the input socket path is longer than 103 bytes; use a shorter directory"
	fullText     = "16 input tickets are open; cancel one or wait 120 s for one to expire"
	badTicket    = "the input ticket is invalid; ask for a new one"
	usage        = "usage: gormlin send-input TICKET"
	noKey        = "no gormlin with this ticket's key answered at the socket; nothing was sent"
	noAnswer     = "ended without an answer: the text is not confirmed placed"
	noGrant      = "gormlin did not confirm the ticket; no text was sent; ask for a new ticket"
	busy         = "the socket closed before the key check ended; neither ticket nor text was sent; if gormlin is running it may be at a connection limit, so retry"
	empty        = "the input is empty; nothing was sent"
	unreadable   = "the input could not be read; nothing was placed"
	unavailable  = "the input channel is unavailable"
	success      = "placed %d characters"
	mismatch     = "gormlin placed %d of %d characters"
	noPlacement  = "nothing placed"
)

const (
	placed byte = iota
	granted
	refused
	tooLarge
	malformed
	notUTF8
	timedOut
	nothing
	unconfirmed
	cancelled
)

var messages = [...]string{
	refused:     "this ticket is unknown, used, cancelled or older than 120 s; ask for a new one",
	tooLarge:    "the text is larger than this field takes in one placement; nothing was placed",
	malformed:   "the stream was not understood; nothing was placed",
	notUTF8:     "the text is not UTF-8; nothing was placed",
	timedOut:    "no text arrived for 60 s; nothing was placed",
	nothing:     "the page or the field is gone; nothing was placed",
	unconfirmed: "gormlin could not confirm the text was placed; read the field before retrying",
	cancelled:   "the stream was cancelled; nothing was placed",
}

const (
	issued = 1 + iota
	expired
	cancelEvent
	accepted
	shed
	handshakeFailed
	grantEvent
	refuseEvent
	cut
	gathered
	placeEvent
	failed
	acceptFailed
)

type Event struct {
	Kind              int
	Serial            uint64
	Code              byte
	Bytes, Characters int
}

type clock func(time.Duration) (<-chan time.Time, func())

func after(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// Joining the callback prevents a retired timer from closing the next phase.
func (c clock) arm(d time.Duration, fire func()) func() {
	t, stop := c(d)
	done, joined := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(joined)
		select {
		case <-t:
			fire()
		case <-done:
		}
	}()
	return func() { close(done); stop(); <-joined }
}
