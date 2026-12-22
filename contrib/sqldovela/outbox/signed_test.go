package outbox_test

import (
	"bytes"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/LautaroTiamat/dovela/contrib/sqldovela/outbox"
	"github.com/LautaroTiamat/dovela/messaging"
)

// signedSuite checks that signed messages survive the round trip through the
// outbox table of d, and that a message changed in the table fails
// verification.
func signedSuite(t *testing.T, db *sql.DB, d outbox.Dialect) {
	ctx := t.Context()
	store, err := outbox.New(db, d, outbox.WithTables("it_signed_outbox", "it_signed_inbox"))
	if err != nil {
		t.Fatal(err)
	}
	drop := func() {
		for _, table := range []string{"it_signed_outbox", "it_signed_inbox"} {
			_, _ = db.Exec("DROP TABLE " + table)
		}
	}
	drop()
	t.Cleanup(drop)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	sg, err := messaging.NewSigner(messaging.SigningKey{ID: "k1", Secret: bytes.Repeat([]byte{1}, messaging.MinSigningSecret)})
	if err != nil {
		t.Fatal(err)
	}
	events := messaging.NewSignedOutbox(store, sg)
	msgs := []messaging.Message{
		{ID: messaging.NewID(), Topic: "books.sold", Key: "7", Payload: []byte(`{"book_id":7}`), Headers: map[string]string{"id": "7", "Accept-Language": "es-AR, ñandú ✓"}},
		{ID: messaging.NewID(), Topic: "books.sold", Key: "8", Payload: []byte(`{"book_id":8}`)},
		// Characters outside ASCII (SQL Server's VARCHAR turned them into ?).
		{ID: messaging.NewID(), Topic: "pedidos.año", Key: "Łukasz-東京-😀", Payload: []byte(`{"book_id":10}`)},
	}
	if err := events.Publish(ctx, msgs...); err != nil {
		t.Fatal(err)
	}
	// Someone with access to the database changes the second message.
	q := `UPDATE it_signed_outbox SET payload = ? WHERE id = ?`
	switch d {
	case outbox.Postgres:
		q = `UPDATE it_signed_outbox SET payload = $1 WHERE id = $2`
	case outbox.SQLServer:
		q = `UPDATE it_signed_outbox SET payload = @p1 WHERE id = @p2`
	}
	if _, err := db.ExecContext(ctx, q, []byte(`{"book_id":9}`), msgs[1].ID); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.Claim(ctx, messaging.NewID(), 10, time.Minute)
	if err != nil || len(claimed) != 3 {
		t.Fatalf("claim %d %v", len(claimed), err)
	}
	if err := sg.Verify(claimed[0].Message, time.Hour); err != nil {
		t.Fatalf("stored message: %v", err)
	}
	if err := sg.Verify(claimed[1].Message, time.Hour); !errors.Is(err, messaging.ErrInvalidSignature) {
		t.Fatalf("changed message: %v", err)
	}
	if m := claimed[2].Message; m.Topic != msgs[2].Topic || m.Key != msgs[2].Key || sg.Verify(m, time.Hour) != nil {
		t.Fatalf("message with other characters: %q %q %v", m.Topic, m.Key, sg.Verify(m, time.Hour))
	}
}
