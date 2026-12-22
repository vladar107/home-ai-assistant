package googlesim

import (
	"bytes"
	"cmp"
	_ "embed"
	"strings"
	"time"
)

// A scrubbed copy of a real message as Gmail stored it; deliveryHeaders follows its shape, so both
// change together when Gmail's behavior is checked again.
//
//go:embed testdata/tagged-delivery.eml
var taggedDelivery []byte

func SampleDelivery() []byte {
	return bytes.Clone(taggedDelivery)
}

func SampleDeliveryFailingDMARC() []byte {
	return bytes.Replace(taggedDelivery, []byte("dmarc=pass"), []byte("dmarc=fail"), 1)
}

func AuthenticationResults(sender, dmarc string) string {
	_, domain, _ := strings.Cut(sender, "@")
	return "mx.google.com; dkim=pass header.i=@" + domain + ` header.s=20260707 header.b="AbCd"; spf=pass (google.com: domain of ` +
		sender + " designates 192.0.2.41 as permitted sender) smtp.mailfrom=" + sender + "; dmarc=" + dmarc +
		" (p=NONE sp=QUARANTINE dis=NONE) header.from=" + domain
}

func deliveryHeaders(message Message) []Header {
	date := message.Received.Format(time.RFC1123Z)
	sender := plainAddress(message.From)
	_, domain, _ := strings.Cut(sender, "@")
	headers := []Header{
		{"Delivered-To", message.DeliveredTo},
		{"Received", "by 2001:db8::1 with SMTP id googlesim; " + date},
		{"Authentication-Results", cmp.Or(message.AuthenticationResults, AuthenticationResults(sender, "pass"))},
		{"Return-Path", "<" + sender + ">"},
		{"Received", "from mail." + domain + " by mx.google.com with SMTPS id googlesim for <" + message.DeliveredTo + "> (Google Transport Security); " + date},
		{"From", message.From},
	}
	if message.ReplyTo != "" {
		headers = append(headers, Header{"Reply-To", message.ReplyTo})
	}
	headers = append(headers,
		Header{"Mime-Version", "1.0"},
		Header{"Subject", message.Subject},
		Header{"Message-Id", message.MessageID},
		Header{"Date", date},
		Header{"To", message.To},
	)
	for _, optional := range []Header{{"Cc", message.Cc}, {"In-Reply-To", message.InReplyTo}, {"References", message.References}} {
		if optional.Value != "" {
			headers = append(headers, optional)
		}
	}
	return append(headers, message.Extra...)
}
