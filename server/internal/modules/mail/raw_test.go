package mail

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

func startRawGmailSearchServer(t *testing.T, respond func(cmd string) []string) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write([]byte("* OK Gimap ready\r\n"))
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					tag, cmd, ok := strings.Cut(sc.Text(), " ")
					if !ok {
						continue
					}
					if strings.HasPrefix(cmd, "UID SEARCH X-GM-RAW ") {
						for _, line := range respond(cmd) {
							_, _ = c.Write([]byte(line + "\r\n"))
						}
					}
					_, _ = c.Write([]byte(tag + " OK done\r\n"))
				}
			}(conn)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestGmailSearchSortsAndDeduplicatesUIDsForPagination(t *testing.T) {
	ctx := context.Background()

	// Real test IMAP server backs SELECT and FETCH, while the Gmail raw search socket returns
	// descending/unsorted and duplicate * SEARCH responses (permitted by RFC 3501).
	srv := newTestIMAP(t)
	for i := 1; i <= 5; i++ {
		srv.appendMessage(t, "INBOX", fmt.Sprintf("From: alice@example.com\r\nTo: me@example.com\r\nSubject: Hit %d\r\n\r\nbody %d\r\n", i, i))
	}

	rawPort := startRawGmailSearchServer(t, func(cmd string) []string {
		switch {
		case strings.Contains(cmd, " UID 1:3"):
			return []string{"* SEARCH 3 1 2 2"}
		case strings.Contains(cmd, " UID 1:1"):
			return []string{"* SEARCH 1"}
		default:
			return []string{"* SEARCH 5 3 0 1", "* SEARCH 4 3 2"}
		}
	})

	s, err := New(t.TempDir(), newMemRecords())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer s.Close()

	gmailAcct := &MailAccount{
		ID:           "acc_gmail",
		Email:        "me@example.com",
		Username:     "me@example.com",
		Password:     "secret",
		Provider:     ProviderGmail,
		Auth:         AuthPassword,
		IMAPHost:     "127.0.0.1",
		IMAPPort:     rawPort,
		IMAPSecurity: "none",
	}
	s.mu.Lock()
	s.accts[gmailAcct.ID.String()] = gmailAcct
	s.mu.Unlock()
	s.imapDial = func(*MailAccount) (*imapclient.Client, error) {
		a := srv.testAccount()
		return dialAndLogin(a, "", nil)
	}

	uids, err := s.gmailSearch(ctx, gmailAcct, "INBOX", "from:alice@example.com", 0)
	if err != nil {
		t.Fatalf("gmailSearch: %v", err)
	}
	wantUIDs := []imap.UID{1, 2, 3, 4, 5}
	if !slices.Equal(uids, wantUIDs) {
		t.Fatalf("gmailSearch UIDs = %v, want %v", uids, wantUIDs)
	}

	page1, err := s.ListMessages(ctx, ListOptions{AccountID: gmailAcct.ID, Mailbox: "INBOX", Query: "from:alice@example.com", Limit: 2})
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	if len(page1.Messages) != 2 || page1.Messages[0].UID != 5 || page1.Messages[1].UID != 4 || !page1.HasMore || page1.NextBeforeUID != 4 {
		t.Fatalf("page1 = %+v, want UIDs [5 4], HasMore=true, NextBeforeUID=4", page1)
	}

	page2, err := s.ListMessages(ctx, ListOptions{AccountID: gmailAcct.ID, Mailbox: "INBOX", Query: "from:alice@example.com", Limit: 2, BeforeUID: page1.NextBeforeUID})
	if err != nil {
		t.Fatalf("page2: %v", err)
	}
	if len(page2.Messages) != 2 || page2.Messages[0].UID != 3 || page2.Messages[1].UID != 2 || !page2.HasMore || page2.NextBeforeUID != 2 {
		t.Fatalf("page2 = %+v, want UIDs [3 2], HasMore=true, NextBeforeUID=2", page2)
	}

	page3, err := s.ListMessages(ctx, ListOptions{AccountID: gmailAcct.ID, Mailbox: "INBOX", Query: "from:alice@example.com", Limit: 2, BeforeUID: page2.NextBeforeUID})
	if err != nil {
		t.Fatalf("page3: %v", err)
	}
	if len(page3.Messages) != 1 || page3.Messages[0].UID != 1 || page3.HasMore {
		t.Fatalf("page3 = %+v, want UIDs [1], HasMore=false", page3)
	}
}
