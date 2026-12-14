package assistant

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestEndDirectionPreservesDisplayedTitle(t *testing.T) {
	ctx := context.Background()
	f := healthHub()
	s := newTestService(t, f)
	leadCustom := "lead-custom"
	leadPrefixed := "lead-prefixed"
	setSettings(t, s, func(v *Settings) {
		v.MachineID = "server"
		v.Main = "main-0"
		v.Leaders = []string{leadCustom, leadPrefixed}
	})
	f.setSessions("server",
		proto.Session{MachineID: "server", SessionID: "main-0", Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: leadCustom, Assistant: true, Status: proto.StatusIdle},
		proto.Session{MachineID: "server", SessionID: leadPrefixed, Assistant: true, Status: proto.StatusIdle},
	)

	s.titleSet("server", leadCustom, "1206 | 探索 | 自编译与多机升级方案落地", titleAuto)
	s.titleSet("server", leadPrefixed, "1206 | 探索 | ENFP成长追踪系统搭建", titleAuto)

	if _, err := s.makeDirection(ctx, leadCustom, "", "", ""); err != nil {
		t.Fatalf("makeDirection custom: %v", err)
	}
	if err := s.setDirectionName(ctx, leadCustom, "滚动升级", directionByUser); err != nil {
		t.Fatalf("setDirectionName: %v", err)
	}
	if _, err := s.makeDirection(ctx, leadPrefixed, "", "", ""); err != nil {
		t.Fatalf("makeDirection prefixed: %v", err)
	}

	for _, id := range []string{leadCustom, leadPrefixed} {
		if ended, err := s.endDirection(ctx, id); err != nil || !ended {
			t.Fatalf("end %s: %v %v", id, ended, err)
		}
	}

	titles, ok := s.conversationTitles()
	if !ok {
		t.Fatal("conversationTitles unavailable")
	}
	if got := titles[leadCustom]; got.title != "滚动升级" {
		t.Fatalf("custom title after endDirection = %+v, want title=%q", got, "滚动升级")
	}
	if by, _ := s.titleOf(leadCustom); by != titleByUser {
		t.Fatalf("custom title by after endDirection = %q, want %q", by, titleByUser)
	}
	if got := titles[leadPrefixed]; got.title != "ENFP成长追踪系统搭建" {
		t.Fatalf("prefixed title after endDirection = %+v, want title=%q", got, "ENFP成长追踪系统搭建")
	}
}
