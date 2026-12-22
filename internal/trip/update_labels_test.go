package trip_test

import (
	"slices"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/trip"
)

func TestUpdateLabelsReadsAReplyAsTheCheckDoes(t *testing.T) {
	t.Parallel()
	labels, ok := trip.UpdateLabels("```json\n" + `{"updates":[
		{"source":"mail","reference":"msg-1","booking":2,"kind":" Changed "},
		{"source":"web","reference":"page-1","booking":"1","kind":"OTHER"},
		{"source":"mail","reference":"msg-2","booking":"the hotel","kind":"cancelled"}]}` + "\n```")
	want := []trip.UpdateLabel{
		{Source: "mail", Reference: "msg-1", Booking: 2, Kind: "changed"},
		{Source: "web", Reference: "page-1", Booking: 1, Kind: "other"},
		{Source: "mail", Reference: "msg-2", Booking: 0, Kind: "cancelled"},
	}
	if !ok || !slices.Equal(labels, want) {
		t.Fatalf("labels = %+v %v, want %+v", labels, ok, want)
	}
	if labels, ok := trip.UpdateLabels(`{"updates":[]}`); !ok || len(labels) != 0 {
		t.Fatalf("no news = %+v %v, want readable and empty", labels, ok)
	}
	for _, reply := range []string{"", "There is no news.", `Here it is: {"updates":[]}`, `{"news":[]}`, `{"updates":[]} done`} {
		if _, ok := trip.UpdateLabels(reply); ok {
			t.Errorf("%q was read", reply)
		}
	}
}
