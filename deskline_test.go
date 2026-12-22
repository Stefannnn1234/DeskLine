package main

import "testing"

func TestDialable(t *testing.T) {
	for in, want := range map[string]string{
		"2125550199": "+12125550199", "12125550199": "+12125550199", "+442079460000": "+442079460000",
		"011442079460000": "+442079460000", "(212) 555-0199": "+12125550199", "411": "411",
		"911": "", "112": "", "933": "", "5550199": "", "": "",
	} {
		if got, _ := dialable(in); got != want {
			t.Errorf("dialable(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestG711RoundTrip(t *testing.T) {
	for v := -32000; v <= 32000; v += 37 {
		for name, got := range map[string]int16{"PCMU": ulawDec[ulawEnc(int16(v))], "PCMA": alawDec[alawEnc(int16(v))]} {
			d := int(got) - v
			if d < 0 {
				d = -d
			}
			if d > 16+max(v, -v)/16 {
				t.Fatalf("%s: %d came back as %d", name, v, got)
			}
		}
	}
}

func TestDigestRFC2617(t *testing.T) {
	f := digestFields(`Digest username="Mufasa", realm="testrealm@host.com", nonce="dcd98b7102dd2f0e8b11d0f600bfb0c093", uri="/dir/index.html", qop=auth, nc=00000001, cnonce="0a4f113b", response="6629fae49393a05397450978507c4ef1"`)
	if got := digestResponse(f, f["username"], f["realm"], "Circle Of Life", "GET"); got != f["response"] {
		t.Fatalf("got %s", got)
	}
}

func TestSDPHold(t *testing.T) {
	s, err := parseSDP([]byte("v=0\r\nc=IN IP4 192.168.1.5\r\nm=audio 11780 RTP/AVP 9 8 0 101\r\na=rtpmap:101 telephone-event/8000\r\na=sendonly\r\n"))
	if err != nil || s.codec != 8 || s.dtmfPT != 101 || s.dir != "sendonly" || s.addr.Port != 11780 {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := parseSDP([]byte("v=0\r\nc=IN IP4 192.168.1.5\r\nm=audio 11780 RTP/AVP 9\r\n")); err == nil {
		t.Fatal("G.722-only offer should be refused")
	}
}

func TestCallerNumber(t *testing.T) {
	if n := callerNumber("Mom", "(415) 555-0123"); n != "+14155550123" {
		t.Fatal(n)
	}
	if n := callerNumber("Unknown", ""); n != "" {
		t.Fatal(n)
	}
}
