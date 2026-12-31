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
	rejectAppend bool
	omitUID      bool
	appends      atomic.Int32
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

func (session *faultSession) Append(folder string, literal imap.LiteralReader,
	options *imap.AppendOptions,
) (*imap.AppendData, error) {
	// The first draft is saved normally. Interrupt the replacement.
	attempt := session.faults.appends.Add(1)
	if attempt == 2 && session.faults.rejectAppend {
		return nil, &imap.Error{Type: imap.StatusResponseTypeNo, Text: "draft refused"}
	}
	data, err := session.Session.Append(folder, literal, options)
	if err != nil {
		return nil, fmt.Errorf("fixture append: %w", err)
	}
	if attempt == 2 {
		if session.faults.omitUID {
			return nil, nil //nolint:nilnil // IMAP OK without APPENDUID has no response data.
		}

		return data, session.finish("APPEND", nil)
	}

	return data, nil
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

func TestSaveDraftUncertainAppend(t *testing.T) {
	for name, tt := range map[string]struct {
		faults    *imapFaults
		wantError string
		count     int
	}{
		"lost reply":        {&imapFaults{loseReply: "APPEND"}, "may have been saved", 2},
		"missing APPENDUID": {&imapFaults{omitUID: true}, "saved without a confirmed UID", 2},
		"rejection":         {&imapFaults{rejectAppend: true}, mail.ErrBridge.Error(), 1},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newFixtureWithIMAP(t, tt.faults.configure)
			old := testDraft(t, fx, "Original")
			args := fmt.Sprintf(
				`{"to":["recipient@example.com"],"subject":"New","body_text":"Example","replace_draft_uid":%d}`,
				old.UID,
			)
			err := fx.tool(t, "save_draft", args, nil)
			if err == nil || !strings.Contains(err.Error(), tt.wantError) ||
				(strings.Contains(err.Error(), "Check Drafts") != (tt.count == 2)) {
				t.Errorf("expected %q, got %v", tt.wantError, err)
			}
			if tt.faults.appends.Load() != 2 || tt.faults.expunges.Load() != 0 {
				t.Fatal("an unconfirmed replacement was repeated or the original was removed")
			}
			page, err := fx.service.Bridge.List(t.Context(), drafts, 0, 0, false, mail.Query{})
			requireNoError(t, err)
			if len(page.Messages) != tt.count {
				t.Errorf("got %d drafts, want %d", len(page.Messages), tt.count)
			}
			var tracked []uint32
			requireNoError(
				t,
				fx.service.DB.SelectContext(t.Context(), &tracked, "SELECT uid FROM drafts"),
			)
			if len(tracked) != 1 || tracked[0] != old.UID {
				t.Fatal("draft ownership changed without APPENDUID")
			}
		})
	}
}
