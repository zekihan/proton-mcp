package mail

import (
	"strings"
	"testing"
)

const (
	protonReceived = "Received: from relay.example.com (relay.example.com [192.0.2.1])\n" +
		" (using TLSv1.3) by mailin001.protonmail.ch (Postfix) with ESMTPS id x\n"
	externalHeader = "X-Pm-Origin: external\n"
	bankFrom       = "From: Example Bank <statement@bank.example.com>\n"
)

func protonResult(result string) string {
	return "Authentication-Results: mail.protonmail.ch; " + result + "\n"
}

//nolint:lll // Headers read better on one line.
func TestSenderVerified(t *testing.T) {
	const good = "dmarc=pass (p=reject dis=none) header.from=bank.example.com"

	others := protonResult("spf=pass smtp.mailfrom=other.example.com") +
		protonResult(`dkim=pass (2048-bit key; unprotected) header.d=bank.example.com`)
	received := protonReceived + externalHeader

	for name, tt := range map[string]struct {
		header string
		want   bool
	}{
		"passed":          {protonResult(good) + others + received + bankFrom, true},
		"other case":      {protonResult(strings.ToUpper(good)) + received + bankFrom, true},
		"no result":       {others + received + bankFrom, false},
		"failed":          {protonResult("dmarc=fail header.from=bank.example.com") + received + bankFrom, false},
		"other domain":    {protonResult("dmarc=pass header.from=example.com") + received + bankFrom, false},
		"no domain":       {protonResult("dmarc=pass") + received + bankFrom, false},
		"other server":    {"Authentication-Results: mx.example.com; " + good + "\n" + received + bankFrom, false},
		"older server":    {"Authentication-Results: mailin001.protonmail.ch; " + good + "\n" + received + bankFrom, false},
		"in a comment":    {protonResult("spf=none (dmarc=pass header.from=bank.example.com)") + received + bankFrom, false},
		"in another":      {protonResult("spf=pass dmarc=pass header.from=bank.example.com") + received + bankFrom, false},
		"no sender":       {protonResult(good) + received, false},
		"second sender":   {protonResult(good) + received + bankFrom + "From: other@example.com\n", false},
		"two addresses":   {protonResult(good) + received + "From: a@bank.example.com, b@example.com\n", false},
		"domain in name":  {protonResult(good) + received + "From: \"a@bank.example.com\" <b@example.com>\n", false},
		"forged beside":   {protonResult("dmarc=none header.from=bank.example.com") + received + bankFrom + protonResult(good), false},
		"forged for real": {protonResult("dmarc=pass header.from=example.com") + received + bankFrom + protonResult(good), false},
		"imported": {
			"Received: by 2001:db8::1 with SMTP id x\n" + externalHeader +
				protonResult(good) + protonReceived + bankFrom, false,
		},
		"imported, marked": {
			protonResult(good) + protonReceived + "X-Pm-Origin: import\n" + bankFrom, false,
		},
		"imported, both marks": {
			"X-Pm-Origin: import\n" + protonResult(good) + received + bankFrom, false,
		},
		"no origin":   {protonResult(good) + protonReceived + bankFrom, false},
		"no received": {protonResult(good) + externalHeader + bankFrom, false},
		"received by a similar name": {
			protonResult(good) + externalHeader + bankFrom +
				"Received: from mail.protonmail.ch by mail.protonmail.ch.example.com with SMTP\n", false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			msg, err := Read([]byte(tt.header+"\nbody"), ReadOptions{})
			if err != nil || msg.SenderVerified != tt.want {
				t.Fatalf("verified = %v, want %v, error %v", msg.SenderVerified, tt.want, err)
			}
		})
	}
}
