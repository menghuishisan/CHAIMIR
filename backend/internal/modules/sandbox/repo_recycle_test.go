package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"chaimir/internal/modules/sandbox/internal/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type recycleIdentityDB struct {
	sqlcgen.DBTX
	args []any
}

func (db *recycleIdentityDB) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	db.args = args
	return recycleIdentityRow{}
}

type recycleIdentityRow struct{}

func (recycleIdentityRow) Scan(...any) error { return pgx.ErrNoRows }

func TestLifecycleOutboxInsertUsesAuthoritativeSandbox(t *testing.T) {
	db := &recycleIdentityDB{}
	repo := &txStore{q: sqlcgen.New(db)}
	sb := Sandbox{ID: 2, TenantID: 1, SourceRef: "experiment:course:instance:3", ScopeRef: "experiment:course:instance:3:run:4"}
	if _, err := repo.CreateSandboxLifecycleOutbox(context.Background(), 5, sb, SandboxLifecycleEventRecycled, "finished", "trace", time.Now()); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	if len(db.args) != 7 || db.args[1] != sb.TenantID || db.args[2] != sb.ID || db.args[5] != int16(2) {
		t.Fatalf("outbox SQL lost sandbox identity: args=%v", db.args)
	}
}

func TestLifecycleOutboxRowRetainsLifecycleScope(t *testing.T) {
	row := sqlcgen.CreateSandboxLifecycleOutboxRow{ID: 5, TenantID: 1, SandboxID: 2,
		SourceRef: "experiment:course:instance:3", ScopeRef: "experiment:course:instance:3:run:4", EventType: 1}
	item, err := sandboxLifecycleOutbox(row)
	if err != nil {
		t.Fatal(err)
	}
	if item.ScopeRef != row.ScopeRef || item.SourceRef != row.SourceRef || item.EventType != SandboxLifecycleEventImageRevoked || item.SandboxID != row.SandboxID || item.TenantID != row.TenantID || item.ID != row.ID {
		t.Fatalf("outbox conversion lost event identity: %+v", item)
	}
}

func TestCompositionPrepullRowRejectsUnencodableImageClosure(t *testing.T) {
	_, err := compositionPrepullFromValues("target", "digest", 1, "attempt", make(chan int), 1, 0, nil, pgtype.Timestamptz{})
	if err == nil || !strings.Contains(err.Error(), "\u7ec4\u5408\u955c\u50cf\u95ed\u5305") {
		t.Fatalf("unencodable image closure was silently discarded: %v", err)
	}
}

func TestCompositionPrepullRowCopiesImageClosure(t *testing.T) {
	closure := []byte(`[{"category":"runtime"}]`)
	item, err := compositionPrepullFromValues("target", "digest", 1, "attempt", closure, 1, 0, nil, pgtype.Timestamptz{})
	if err != nil {
		t.Fatal(err)
	}
	closure[2] = 'X'
	if string(item.ImageClosure) != `[{"category":"runtime"}]` {
		t.Fatalf("row conversion retained mutable driver bytes: %s", item.ImageClosure)
	}
	var decoded any
	if err := json.Unmarshal(item.ImageClosure, &decoded); err != nil {
		t.Fatalf("row conversion returned invalid JSON: %v", err)
	}
}
