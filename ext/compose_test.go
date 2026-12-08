package ext_test

import (
	"strings"
	"testing"

	"github.com/sollniss/dokime"
	"github.com/sollniss/dokime/ext"
	"github.com/sollniss/dokime/httpenv"
)

// CompBase is the base type of the protocol.
type CompBase struct{ N int }

// CompCoreExt embeds the core of each protocol.
type CompCoreExt[Self any] struct {
	*ext.MixinBase[Self]
}

// CompBaseExt embeds the base of the protocol.
type CompBaseExt struct {
	*CompBase
}

type (
	compPlain    struct{ CompBase }
	compWithCore struct {
		CompBase
		CompCoreExt[*compWithCore]
	}
	compWithBaseExt struct {
		CompBase
		CompBaseExt
	}
	compWithCorePtr struct {
		CompBase
		*CompCoreExt[*compWithCorePtr]
	}
)

func TestEmbeds_ReportsWhetherTypeEmbedsCore(t *testing.T) {
	for _, tc := range []struct {
		name   string
		embeds func() bool
		want   bool
	}{
		{"no extension", ext.Embeds[*compPlain, CompBase, ext.MixinBase[*compPlain]], false},
		{"core extension", ext.Embeds[*compWithCore, CompBase, ext.MixinBase[*compWithCore]], true},
		{"extension embeds base", ext.Embeds[*compWithBaseExt, CompBase, ext.MixinBase[*compWithBaseExt]], false},
		{"core extension as pointer", ext.Embeds[*compWithCorePtr, CompBase, ext.MixinBase[*compWithCorePtr]], true},
		{"not struct pointer", ext.Embeds[compPlain, CompBase, ext.MixinBase[compPlain]], false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.embeds(); got != tc.want {
				t.Errorf("Embeds: got %v, want %v", got, tc.want)
			}
		})
	}
}

// ReqCore is the core type of a protocol, as the request extensions of HTTP
// have their own core.
type ReqCore struct{ path string }

type ReqBase struct {
	ReqCore
}

// PathExt is an extension that embeds the core of the protocol.
type PathExt struct{ *ReqCore }

type myReq struct {
	ReqBase
	PathExt
}

func TestCompose_PointsExtensionAtBaseCore(t *testing.T) {
	r := ext.Compose(func(b *ReqBase, _ *myReq) *ReqCore {
		b.path = "/users"
		return &b.ReqCore
	})
	if r.PathExt.ReqCore != &r.ReqBase.ReqCore || r.PathExt.path != "/users" {
		t.Fatalf("the extension must point to the core of the base, got %+v", r.PathExt)
	}
}

func TestCheckComposite_ErrorWithoutBase(t *testing.T) {
	err := ext.CheckComposite[*compPlain, ReqBase, ReqCore]()
	if err == nil || !strings.Contains(err.Error(), "no embedded field of type ext_test.ReqBase") {
		t.Fatalf("err = %v", err)
	}
}

func TestSessionRef_PanicsWhenUnbound(t *testing.T) {
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "not bound") {
			t.Fatalf("an unbound SessionRef must panic, got %q", msg)
		}
	}()
	var unbound ext.SessionRef
	unbound.Session()
}

func TestNewSessionRef_KeepsSession(t *testing.T) {
	httpenv.Run(t, nil, func(s *httpenv.Session) {
		ref := ext.NewSessionRef(s)
		if ref.Session() != dokime.CoreOf(s) {
			t.Error("NewSessionRef must keep the session")
		}
	})
}
