package server

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"

	"github.com/zekihan/proton-mcp/internal/mail"
)

// Exercise UIDPLUS without MOVE, including losing a reply after the mailbox changed.
type imapFaults struct {
	rejectStores int32
	loseReply    string
	copies       atomic.Int32
	stores       atomic.Int32
	expunges     atomic.Int32
}

func (faults *imapFaults) configure(options *imapserver.Options) {
	delete(options.Caps, imap.CapIMAP4rev2)
	options.Caps[imap.CapUIDPlus] = struct{}{}
	newSession := options.NewSession
	options.NewSession = func(conn *imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
		session, greeting, err := newSession(conn)
		if err != nil {
			return nil, nil, err
		}

		return &faultSession{Session: session, faults: faults, conn: conn}, greeting, nil
	}
}

type faultSession struct {
	imapserver.Session

	faults *imapFaults
	conn   *imapserver.Conn
}

func (session *faultSession) Copy(set imap.NumSet, dest string) (*imap.CopyData, error) {
	session.faults.copies.Add(1)
	data, err := session.Session.Copy(set, dest)

	return data, session.finish("COPY", err)
}

func (session *faultSession) Store(writer *imapserver.FetchWriter, set imap.NumSet,
	flags *imap.StoreFlags, options *imap.StoreOptions,
) error {
	if session.faults.stores.Add(1) <= session.faults.rejectStores {
		return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "temporary flag update failure"}
	}

	return session.finish("STORE", session.Session.Store(writer, set, flags, options))
}

func (session *faultSession) Expunge(writer *imapserver.ExpungeWriter, uids *imap.UIDSet) error {
	session.faults.expunges.Add(1)

	return session.finish("EXPUNGE", session.Session.Expunge(writer, uids))
}

func (session *faultSession) finish(command string, err error) error {
	if err != nil {
		return fmt.Errorf("fixture %s: %w", command, err)
	}
	if session.faults.loseReply == command {
		_ = session.conn.NetConn().Close()
	}

	return nil
}

func TestMoveAfterCopy(t *testing.T) {
	for name, tt := range map[string]struct {
		rejectStores     int32
		loseReply        string
		wantError        string
		stores, expunges int32
		source           int
	}{
		"temporary refusal":  {rejectStores: 1, stores: 2, expunges: 1},
		"persistent refusal": {rejectStores: 2, stores: 2, source: 1, wantError: "copied"},
		"lost COPY reply":    {loseReply: "COPY", source: 1, wantError: "could not be confirmed"},
		"lost STORE reply":   {loseReply: "STORE", stores: 1, source: 1, wantError: "copied"},
		"lost EXPUNGE reply": {loseReply: "EXPUNGE", stores: 1, expunges: 1, wantError: "copied"},
	} {
		t.Run(name, func(t *testing.T) {
			faults := &imapFaults{rejectStores: tt.rejectStores, loseReply: tt.loseReply}
			fx := newFixtureWithIMAP(t, faults.configure)
			uid := fx.append(t, inbox, htmlEmail)
			other := fx.append(t, inbox, multipartEmail, imap.FlagDeleted)
			err := fx.tool(t, "move_messages",
				fmt.Sprintf(`{"folder":"INBOX","uids":[%d],"to_folder":"Trash"}`, uid), nil)
			if tt.wantError == "" {
				requireNoError(t, err)
			} else if err == nil || !strings.Contains(err.Error(), tt.wantError) ||
				!strings.Contains(err.Error(), "Check both folders") {
				t.Errorf(
					"expected %q and guidance to check both folders, got %v",
					tt.wantError,
					err,
				)
			}

			if faults.copies.Load() != 1 || faults.stores.Load() != tt.stores ||
				faults.expunges.Load() != tt.expunges {
				t.Errorf("COPY, STORE, EXPUNGE counts = %d, %d, %d", faults.copies.Load(),
					faults.stores.Load(), faults.expunges.Load())
			}
			for folder, want := range map[string]int{inbox: tt.source + 1, "Trash": 1} {
				page, listErr := fx.service.Bridge.List(
					t.Context(),
					folder,
					0,
					0,
					false,
					mail.Query{},
				)
				requireNoError(t, listErr)
				if len(page.Messages) != want {
					t.Errorf("%s has %d messages, want %d", folder, len(page.Messages), want)
				}
			}
			_, _, err = fx.service.Bridge.Raw(t.Context(), inbox, other)
			requireNoError(t, err)
		})
	}
}
