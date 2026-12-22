package prepared

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/operation"
)

func fixtureRecord(t *testing.T) Record {
	t.Helper()
	f := fixtureEvidence(t)
	u, err := BindUpdate(f.input, f.preview, f.owned, f.containers, f.images)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	return Record{Version: RecordVersion, JournalID: strings.Repeat("1", 32), PriorRequestID: strings.Repeat("2", 32), StageID: strings.Repeat("3", 32), ManifestDigest: operation.Digest("fixture manifest"), ToolchainDigest: operation.Digest("fixture toolchain"), PolicyDigest: operation.Digest("fixture policy"), IssuedAt: now, ExpiresAt: now.Add(MaxLifetime), Update: u}
}

func TestPreparedRecordCanonicalIdentity(t *testing.T) {
	r := fixtureRecord(t)
	body, id, err := EncodeRecord(r)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeRecord(body, id, r.IssuedAt)
	if err != nil || decoded.JournalID != r.JournalID || len(decoded.Update.Replacements) != 2 {
		t.Fatal("unable to reopen valid typed record", err)
	}
	for name, mutate := range map[string]func(*Record){
		"journal":     func(r *Record) { r.JournalID = strings.Repeat("4", 32) },
		"predecessor": func(r *Record) { r.PriorRequestID = strings.Repeat("4", 32) },
		"source":      func(r *Record) { r.ManifestDigest = operation.Digest("different") },
		"target":      func(r *Record) { r.Update.Target.QualifiedIdentityDigest = operation.Digest("different") },
		"image id": func(r *Record) {
			for i := range r.Update.Replacements {
				r.Update.Replacements[i].ImageID = operation.Digest("different")
			}
		},
		"toolchain": func(r *Record) { r.ToolchainDigest = operation.Digest("different") },
		"policy":    func(r *Record) { r.PolicyDigest = operation.Digest("different") },
	} {
		t.Run(name, func(t *testing.T) {
			copy := fixtureRecord(t)
			mutate(&copy)
			other, otherID, e := EncodeRecord(copy)
			if e != nil || otherID == id {
				t.Fatal("scope change did not change canonical identity", e)
			}
			if _, e = DecodeRecord(other, id, r.IssuedAt); !errors.Is(e, ErrRecord) {
				t.Fatal("scope change accepted using stale digest")
			}
		})
	}
}

func TestPreparedRecordRejectsUnusableInput(t *testing.T) {
	r := fixtureRecord(t)
	body, id, err := EncodeRecord(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, now := range []time.Time{{}, r.IssuedAt.Add(-time.Second), r.ExpiresAt} {
		if _, e := DecodeRecord(body, id, now); !errors.Is(e, ErrRecord) {
			t.Fatal("unusable candidate time accepted")
		}
	}
	for _, invalid := range [][]byte{
		append([]byte(" "), body...),
		bytes.Replace(body, []byte(`"journalId":`), []byte(`"unexpected":true,"journalId":`), 1),
		bytes.Replace(body, []byte(`"journalId":`), []byte(`"journalId":"duplicate","journalId":`), 1),
		bytes.Repeat([]byte("x"), MaxRecordBytes+1),
	} {
		match := operation.Digest(RecordVersion + "\x00" + string(invalid))
		if _, e := DecodeRecord(invalid, match, r.IssuedAt); !errors.Is(e, ErrRecord) {
			t.Fatal("noncanonical or oversized record accepted")
		}
	}
	for name, mutate := range map[string]func(*Record){
		"excess lifetime":       func(r *Record) { r.ExpiresAt = r.ExpiresAt.Add(time.Second) },
		"unsorted actions":      func(r *Record) { a := r.Update.Replacements; a[0], a[1] = a[1], a[0] },
		"aliased old container": func(r *Record) { r.Update.Replacements[0].OldID = r.Update.Replacements[1].OldID },
		"inconsistent image id": func(r *Record) { r.Update.Replacements[0].ImageID = operation.Digest("different") },
	} {
		t.Run(name, func(t *testing.T) {
			r := fixtureRecord(t)
			mutate(&r)
			if data, id, e := EncodeRecord(r); !errors.Is(e, ErrRecord) || data != nil || id != "" {
				t.Fatal("invalid private evidence was encoded")
			}
		})
	}
}
