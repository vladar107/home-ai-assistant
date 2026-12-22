package prompt

import "testing"

func TestMailTriage(t *testing.T) {
	t.Parallel()
	checkGolden(t, "mail-triage", MailTriage([]string{"m1", "m2"}, ""))
	checkGolden(t, "mail-triage-routine-reply", MailTriage([]string{"m1"}, "  Answer routine mail with the reply tool.  "))
}
