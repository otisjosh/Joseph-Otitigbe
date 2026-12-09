package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/otisjosh/Joseph-Otitigbe/internal/records"
)

func TestListRecordsBreaksTimestampTiesByID(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewStore(pool)

	fixed := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	created := make([]records.Record, 0, 3)
	for _, input := range []struct{ name, email string }{
		{"First", "first@example.com"},
		{"Second", "second@example.com"},
		{"Third", "third@example.com"},
	} {
		record, err := store.Create(ctx, input.name, input.email)
		if err != nil {
			t.Fatalf("Create(%q) error = %v", input.name, err)
		}
		if _, err := pool.Exec(ctx, "UPDATE atlas_records SET created_at = $1 WHERE id = $2", fixed, record.ID); err != nil {
			t.Fatalf("set created_at for %q: %v", input.name, err)
		}
		created = append(created, record)
	}

	descending, err := store.List(ctx, records.ListOptions{Limit: 2})
	if err != nil {
		t.Fatalf("descending List() error = %v", err)
	}
	if len(descending.Records) != 2 || descending.Records[0].ID != created[2].ID || descending.Records[1].ID != created[1].ID || descending.Next == nil {
		t.Fatalf("descending page = %+v, next = %+v, want third, second, and a cursor", descending.Records, descending.Next)
	}
	descendingNext, err := store.List(ctx, records.ListOptions{Limit: 2, After: descending.Next})
	if err != nil || len(descendingNext.Records) != 1 || descendingNext.Records[0].ID != created[0].ID {
		t.Fatalf("descending next page = %+v, error = %v, want first", descendingNext.Records, err)
	}

	ascending, err := store.List(ctx, records.ListOptions{Limit: 2, Ascending: true})
	if err != nil {
		t.Fatalf("ascending List() error = %v", err)
	}
	if len(ascending.Records) != 2 || ascending.Records[0].ID != created[0].ID || ascending.Records[1].ID != created[1].ID || ascending.Next == nil {
		t.Fatalf("ascending page = %+v, next = %+v, want first, second, and a cursor", ascending.Records, ascending.Next)
	}
	ascendingNext, err := store.List(ctx, records.ListOptions{Limit: 2, Ascending: true, After: ascending.Next})
	if err != nil || len(ascendingNext.Records) != 1 || ascendingNext.Records[0].ID != created[2].ID {
		t.Fatalf("ascending next page = %+v, error = %v, want third", ascendingNext.Records, err)
	}
}

func TestListRecordsFiltersSortsAndPaginates(t *testing.T) {
	pool := isolatedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewStore(pool)

	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	inputs := []struct{ name, email string }{
		{"Ada Lovelace", "ada@example.com"},
		{"Grace Hopper", "grace@navy.example"},
		{"Alan Turing", "alan@example.com"},
		{"Katherine Johnson", "katherine@nasa.example"},
	}
	created := make([]records.Record, 0, len(inputs))
	for i, input := range inputs {
		record, err := store.Create(ctx, input.name, input.email)
		if err != nil {
			t.Fatalf("Create(%q) error = %v", input.name, err)
		}
		createdAt := base.Add(time.Duration(i) * time.Minute)
		if _, err := pool.Exec(ctx, "UPDATE atlas_records SET created_at = $1 WHERE id = $2", createdAt, record.ID); err != nil {
			t.Fatalf("set created_at for %q: %v", input.name, err)
		}
		record.CreatedAt = createdAt
		created = append(created, record)
	}

	first, err := store.List(ctx, records.ListOptions{Limit: 2})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(first.Records) != 2 || first.Records[0].ID != created[3].ID || first.Records[1].ID != created[2].ID {
		t.Fatalf("first page = %+v, want katherine then alan", first.Records)
	}
	if first.Next == nil {
		t.Fatal("first page next cursor = nil, want a cursor")
	}
	second, err := store.List(ctx, records.ListOptions{Limit: 2, After: first.Next})
	if err != nil {
		t.Fatalf("second List() error = %v", err)
	}
	if len(second.Records) != 2 || second.Records[0].ID != created[1].ID || second.Records[1].ID != created[0].ID {
		t.Fatalf("second page = %+v, want grace then ada", second.Records)
	}
	if second.Next != nil {
		t.Fatalf("second page next cursor = %+v, want nil", second.Next)
	}

	ascending, err := store.List(ctx, records.ListOptions{Limit: 10, Ascending: true})
	if err != nil {
		t.Fatalf("ascending List() error = %v", err)
	}
	for i, record := range created {
		if ascending.Records[i].ID != record.ID {
			t.Fatalf("ascending record %d = %d, want %d", i, ascending.Records[i].ID, record.ID)
		}
	}

	searched, err := store.List(ctx, records.ListOptions{Search: "EXAMPLE.COM", Limit: 10})
	if err != nil || len(searched.Records) != 2 || searched.Records[0].ID != created[2].ID || searched.Records[1].ID != created[0].ID {
		t.Fatalf("search results = %+v, error = %v, want alan then ada", searched.Records, err)
	}
	named, err := store.List(ctx, records.ListOptions{Name: "LOVELACE", Limit: 10})
	if err != nil || len(named.Records) != 1 || named.Records[0].ID != created[0].ID {
		t.Fatalf("name filter = %+v, error = %v, want ada", named.Records, err)
	}
	emailed, err := store.List(ctx, records.ListOptions{Email: "NASA", Limit: 10})
	if err != nil || len(emailed.Records) != 1 || emailed.Records[0].ID != created[3].ID {
		t.Fatalf("email filter = %+v, error = %v, want katherine", emailed.Records, err)
	}

	after := base.Add(time.Minute)
	before := base.Add(2 * time.Minute)
	ranged, err := store.List(ctx, records.ListOptions{CreatedAfter: &after, CreatedBefore: &before, Limit: 10})
	if err != nil || len(ranged.Records) != 2 || ranged.Records[0].ID != created[2].ID || ranged.Records[1].ID != created[1].ID {
		t.Fatalf("created range = %+v, error = %v, want alan then grace", ranged.Records, err)
	}

	empty, err := store.List(ctx, records.ListOptions{Search: "nobody", Limit: 10})
	if err != nil || empty.Records == nil || len(empty.Records) != 0 || empty.Next != nil {
		t.Fatalf("empty List() = %+v, error = %v, want non-nil empty slice", empty, err)
	}
}
