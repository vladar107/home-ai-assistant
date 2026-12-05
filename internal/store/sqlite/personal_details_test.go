package sqlite

import (
	"errors"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/personal"
)

func readPersonalDetails(t *testing.T, store *Store, principalID string) personal.Details {
	t.Helper()
	details, err := store.PersonalDetails(t.Context(), principalID)
	if err != nil {
		t.Fatal(err)
	}
	return details
}

func setPersonalDetail(t *testing.T, store *Store, principalID string, kind personal.Kind, text string) {
	t.Helper()
	if err := store.SetPersonalDetail(t.Context(), principalID, kind, text); err != nil {
		t.Fatal(err)
	}
}

func TestPersonalDetailsSetReplaceAndClear(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	if details := readPersonalDetails(t, store, "alice"); details != (personal.Details{}) {
		t.Fatalf("a principal without details read %+v", details)
	}

	setPersonalDetail(t, store, "alice", personal.Email, " Pat.Doe@Example.com ")
	setPersonalDetail(t, store, "alice", personal.Phone, "0031 6 12345678")
	setPersonalDetail(t, store, "alice", personal.Address, "Exampleweg 12 B\n1234ab Sampleton\n")
	want := personal.Details{
		Email: "pat.doe@example.com",
		Phone: "+31612345678",
		Address: personal.PostalAddress{
			Text: "Exampleweg 12 B\n1234ab Sampleton", Street: "Exampleweg", HouseNumber: "12", Addition: "B", Postcode: "1234AB",
		},
	}
	if details := readPersonalDetails(t, store, "alice"); details != want {
		t.Fatalf("details = %+v; want %+v", details, want)
	}
	if rows := countRows(t, store, `SELECT COUNT(*) FROM personal_details WHERE principal_id = ? AND value = ?`, "alice", "+31612345678"); rows != 1 {
		t.Fatalf("the phone is not stored normalized: %d rows", rows)
	}

	setPersonalDetail(t, store, "alice", personal.Phone, "+44 20 7946 0958")
	if details := readPersonalDetails(t, store, "alice"); details.Phone != "+442079460958" || details.Email != want.Email {
		t.Fatalf("after a replace details = %+v", details)
	}
	if rows := countRows(t, store, `SELECT COUNT(*) FROM personal_details WHERE principal_id = ?`, "alice"); rows != 3 {
		t.Fatalf("a replace left %d rows, want 3", rows)
	}

	if err := store.SetPersonalDetail(ctx, "alice", personal.Phone, "06 12345678"); !errors.Is(err, personal.ErrNoCountryCode) {
		t.Fatalf("a phone without a country code: %v", err)
	}
	if err := store.SetPersonalDetail(ctx, "alice", personal.Address, "Exampleweg 12"); !errors.Is(err, personal.ErrNoPostcode) {
		t.Fatalf("an address without a postcode: %v", err)
	}
	if details := readPersonalDetails(t, store, "alice"); details.Phone != "+442079460958" || details.Address != want.Address {
		t.Fatalf("a refused value changed the details: %+v", details)
	}

	if err := store.ClearPersonalDetail(ctx, "alice", personal.Phone); err != nil {
		t.Fatal(err)
	}
	if err := store.ClearPersonalDetail(ctx, "alice", personal.Phone); err != nil {
		t.Fatalf("clearing a cleared detail: %v", err)
	}
	if details := readPersonalDetails(t, store, "alice"); details.Has(personal.Phone) || details.Email != want.Email || details.Address != want.Address {
		t.Fatalf("after a clear details = %+v", details)
	}
}

func TestPersonalDetailsAreNeverSharedBetweenPrincipals(t *testing.T) {
	t.Parallel()
	store, ctx := openTestStore(t)
	setPersonalDetail(t, store, "alice", personal.Email, "alice.contact@example.com")
	setPersonalDetail(t, store, "alice", personal.Phone, "+31612345678")

	if details := readPersonalDetails(t, store, "bob"); details != (personal.Details{}) {
		t.Fatalf("bob read alice's details: %+v", details)
	}
	setPersonalDetail(t, store, "bob", personal.Email, "bob.contact@example.com")
	if err := store.ClearPersonalDetail(ctx, "bob", personal.Phone); err != nil {
		t.Fatal(err)
	}
	if details := readPersonalDetails(t, store, "alice"); details.Email != "alice.contact@example.com" || details.Phone != "+31612345678" {
		t.Fatalf("bob's writes changed alice's details: %+v", details)
	}
	if details := readPersonalDetails(t, store, "bob"); details != (personal.Details{Email: "bob.contact@example.com"}) {
		t.Fatalf("bob's details = %+v", details)
	}
}

func TestRevokingAPrincipalDeletesItsPersonalDetails(t *testing.T) {
	t.Parallel()
	store, _ := openTestStore(t)
	setPersonalDetail(t, store, "alice", personal.Email, "alice.contact@example.com")
	setPersonalDetail(t, store, "bob", personal.Email, "bob.contact@example.com")
	setPersonalDetail(t, store, "bob", personal.Address, "Exampleweg 12B\n1234 AB Sampleton")

	bootstrap(t, store, configuredAlice)

	if rows := countRows(t, store, `SELECT COUNT(*) FROM personal_details WHERE principal_id = ?`, "bob"); rows != 0 {
		t.Fatalf("a revoked principal kept %d rows", rows)
	}
	if details := readPersonalDetails(t, store, "alice"); details.Email != "alice.contact@example.com" {
		t.Fatalf("revoking bob changed alice's details: %+v", details)
	}
}
