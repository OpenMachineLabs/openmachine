package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/deviceapi"
)

const (
	// A request that waits for its person's approval is asked about at most once at a time, 20
	// seconds after a failed call began, and the machine's calls stay within 20 a minute.
	waitRetry = 20 * time.Second
	maxWaits  = 20
)

// requestExpired is Cloud's text when nobody approved a request in time, which om shows too.
const requestExpired = "Nobody approved within 5 minutes. Nothing reached GitHub. Run the command again."

// approvalLines is what a command shows while it waits for its person's approval.
const approvalLines = "Open Machine needs your approval.\nAllow it in Desktop or the Console.\n" +
	"Waiting up to 5 minutes. If this command stops, run it again.\n"

// StillEvery is how often a wait says it still waits, so that an agent's silence timeout never ends
// it and an agent whose command was stopped learns why; tests shorten it.
var StillEvery = time.Minute

// stillLine says a wait still lasts, with until's minutes left.
func stillLine(until time.Time) string {
	return fmt.Sprintf("Still waiting for your approval, %d min left. If this command stops, run it again.\n",
		(time.Until(until)+time.Minute-1)/time.Minute)
}

// approval answers a side-band push of a team operation that Cloud refused until its person
// approves it, e: it says so in band 2, waits, and returns "" once the push may be sent again, else
// the refusal to show.
func (b *Broker) approval(ctx context.Context, w http.ResponseWriter, e *cloudError, answered *bool) string {
	if !*answered {
		w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
		w.Header().Set("Cache-Control", "no-store")
		*answered = true
	}
	say := func(text string) {
		for line := range strings.Lines(text) {
			payload := append([]byte{2}, line...)
			fmt.Fprintf(w, "%04x%s", len(payload)+4, payload)
		}
		http.NewResponseController(w).Flush()
	}
	say(approvalLines)
	return b.approved(ctx, e, say)
}

// approved waits until Cloud answers the request e names, sharing each wait with every command
// waiting on it, saying each StillEvery that it still waits, and returns "" when its person approved
// it, else why it ends: Cloud's refusal, the session ending, or the request expiring.
func (b *Broker) approved(ctx context.Context, e *cloudError, say func(string)) string {
	deadline := time.Now().Add(time.Duration(e.ExpiresIn) * time.Second)
	for said := time.Now(); time.Now().Before(deadline); {
		if time.Since(said) >= StillEvery {
			say(stillLine(deadline))
			said = time.Now()
		}
		until := said.Add(StillEvery) // the call in flight goes on, and the next await shares it
		if deadline.Before(until) {
			until = deadline
		}
		state, err := b.await(ctx, e.Request, until)
		var ce *cloudError
		switch {
		case state == "approved":
			return ""
		case ctx.Err() != nil || b.waitCtx.Err() != nil:
			return "this SSH session has ended, and its GitHub access with it"
		case errors.As(err, &ce) && ce.Final():
			return cmp.Or(ce.Message, fmt.Sprintf("Cloud answered %d", ce.Status))
		}
	}
	return requestExpired
}

// asks keeps the request a refusal e names as one this broker may wait on, until it expires.
func (b *Broker) asks(e *cloudError) {
	if e.Code != "github_approval_required" || !requestID.MatchString(e.Request) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	maps.DeleteFunc(b.asked, func(_ string, until time.Time) bool { return time.Since(until) > time.Minute })
	b.asked[e.Request] = time.Now().Add(time.Duration(e.ExpiresIn) * time.Second)
}

// waiting is one request whose commands wait for its person's approval.
type waiting struct {
	since  time.Time // when its first command began to wait: its place in line
	failed time.Time // when its last failed Cloud call began
	ended  time.Time // when its last Cloud call ended
	call   *waitCall // the Cloud call in flight, or nil
}

// waitCall is one Cloud wait call and, once done is closed, its answer.
type waitCall struct {
	done  chan struct{}
	state string
	err   error
}

// wait answers om's /v1/wait: Cloud's next answer to the session's request, {state} while it waits or
// once approved, or its refusal.
func (b *Broker) wait(w http.ResponseWriter, r *http.Request) {
	g, err := b.session(r)
	if err != nil {
		unavailable(w, err)
		return
	}
	var in struct {
		Request string `json:"request"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&in) != nil || !requestID.MatchString(in.Request) {
		fail(w, http.StatusBadRequest, "invalid_fields", "send the request")
		return
	}
	b.mu.Lock()
	until, ok := b.asked[in.Request]
	b.mu.Unlock()
	switch {
	case !ok:
		fail(w, http.StatusNotFound, "github_request_unavailable", "This request is not waiting for this device.")
		return
	case time.Now().After(until):
		fail(w, http.StatusForbidden, "github_request_expired", requestExpired)
		return
	}
	ctx, cancel := g.context(r.Context())
	defer cancel()
	state, err := b.await(ctx, in.Request, time.Now().Add(callDeadline))
	if err != nil {
		cloudFailure(w, err)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"state": state})
}

// await returns Cloud's answer to the wait call for request in flight, or to the next one, which it
// starts, or ctx's error once ctx ends or deadline passes first.
func (b *Broker) await(ctx context.Context, request string, deadline time.Time) (string, error) {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	b.mu.Lock()
	if err := b.waitCtx.Err(); err != nil {
		b.mu.Unlock()
		return "", err
	}
	q := b.waits[request]
	if q == nil {
		for id, o := range b.waits {
			if o.call == nil && time.Since(o.ended) > time.Minute {
				delete(b.waits, id)
			}
		}
		q = &waiting{since: time.Now()}
		b.waits[request] = q
	}
	c := q.call
	if c == nil {
		c = &waitCall{done: make(chan struct{})}
		q.call = c
		b.waiters.Go(func() { b.callWait(request, q, c) })
	}
	b.mu.Unlock()
	select {
	case <-c.done:
		return c.state, c.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// callWait makes c, request's Cloud wait call: 20 seconds after a failed one began at the earliest,
// and within the machine's 20 a minute.
func (b *Broker) callWait(request string, q *waiting, c *waitCall) {
	b.mu.Lock()
	failed := q.failed
	b.mu.Unlock()
	if !failed.IsZero() {
		deviceapi.Sleep(b.waitCtx, time.Until(failed.Add(waitRetry)))
	}
	b.slot(q)
	began := time.Now()
	var r struct {
		State string `json:"state"`
	}
	err := b.waitCtx.Err()
	if err == nil {
		err = b.api.PostJSON(b.waitCtx, "code/github/wait", map[string]any{"v": 1, "request": request}, &r)
	}
	if err == nil && r.State != "waiting" && r.State != "approved" {
		err = fmt.Errorf("native: Cloud answered a request's wait with %q", r.State)
	}
	var ce *cloudError
	b.mu.Lock()
	q.failed, q.ended, q.call = time.Time{}, time.Now(), nil
	if err != nil && !(errors.As(err, &ce) && ce.Final()) {
		q.failed = began
	}
	b.mu.Unlock()
	c.state, c.err = r.State, err
	close(c.done)
}

// slot holds q's next Cloud wait call until the machine has made fewer than 20 in the last minute
// and no request that began to wait before q's is held for one.
func (b *Broker) slot(q *waiting) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.queued = append(b.queued, q)
	defer func() {
		b.queued = slices.DeleteFunc(b.queued, func(o *waiting) bool { return o == q })
		close(b.freed)
		b.freed = make(chan struct{})
	}()
	for b.waitCtx.Err() == nil {
		now := time.Now()
		b.calls = slices.DeleteFunc(b.calls, func(t time.Time) bool { return now.Sub(t) >= time.Minute })
		first := !slices.ContainsFunc(b.queued, func(o *waiting) bool { return o.since.Before(q.since) })
		if first && len(b.calls) < maxWaits {
			b.calls = append(b.calls, now)
			return
		}
		freed, next := b.freed, time.Minute
		if len(b.calls) >= maxWaits {
			next = time.Minute - now.Sub(b.calls[0])
		}
		b.mu.Unlock()
		select {
		case <-b.waitCtx.Done():
		case <-freed:
		case <-time.After(next):
		}
		b.mu.Lock()
	}
}
