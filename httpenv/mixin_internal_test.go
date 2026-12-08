package httpenv

import "testing"

func TestBuiltRequestList_KeepsOnlyUnsent(t *testing.T) {
	var l builtRequestList
	var unsent []*builtRequest
	for i := range 10000 {
		rec := &builtRequest{path: "/x"}
		l.add(rec)
		if i%100 == 0 {
			unsent = append(unsent, rec)
			continue
		}
		rec.sent.Store(true)
	}
	// The list holds the 100 unsent records and at most 1 full capacity of
	// sent records that wait until the list removes them.
	if n := len(l.recs); n > 4*len(unsent) {
		t.Errorf("the list holds %d records for %d unsent builders", n, len(unsent))
	}
	held := make(map[*builtRequest]bool, len(l.recs))
	for _, r := range l.recs {
		held[r] = true
	}
	for _, r := range unsent {
		if !held[r] {
			t.Fatal("the list dropped the record of an unsent builder")
		}
	}
}

func TestBuiltRequestList_KeepsAllWhenNoneSent(t *testing.T) {
	var l builtRequestList
	for range 1000 {
		l.add(&builtRequest{})
	}
	if len(l.recs) != 1000 {
		t.Errorf("got %d records, want 1000", len(l.recs))
	}
}
