package sshserver

import (
	"strings"
	"testing"

	"github.com/charmbracelet/ssh"
)

type fakeSession struct{ ssh.Session }

func (fakeSession) User() string { return "user" }

type recordHooks struct{ log []string }

func (r *recordHooks) Open(ssh.Session)  { r.log = append(r.log, "open") }
func (r *recordHooks) Close(ssh.Session) { r.log = append(r.log, "close") }

func TestSessionHooksWrapTheHandler(t *testing.T) {
	hooks := &recordHooks{}
	h := trackSessions(nil, nil, hooks)(func(ssh.Session) {
		hooks.log = append(hooks.log, "handler")
	})
	h(fakeSession{})
	if got := strings.Join(hooks.log, ","); got != "open,handler,close" {
		t.Fatalf("order %s", got)
	}
}

func TestSessionHooksCloseAfterAPanic(t *testing.T) {
	hooks := &recordHooks{}
	h := trackSessions(nil, nil, hooks)(func(ssh.Session) { panic("boom") })
	func() {
		defer func() { _ = recover() }()
		h(fakeSession{})
	}()
	if got := strings.Join(hooks.log, ","); got != "open,close" {
		t.Fatalf("order %s", got)
	}
}
