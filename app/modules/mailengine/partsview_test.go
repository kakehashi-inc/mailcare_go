package mailengine

import (
	"strings"
	"testing"
)

func TestInspectMessageDeliveryReport(t *testing.T) {
	mp := InspectMessage(readSample(t, "postfix_dsn.eml"))
	roles := make([]string, 0, len(mp.Parts))
	for _, p := range mp.Parts {
		roles = append(roles, p.Role)
	}
	want := []string{PartRoleMultipart, PartRoleText, PartRoleDeliveryStatus, PartRoleOriginalMessage, PartRoleOther}
	if strings.Join(roles, ",") != strings.Join(want, ",") {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	if p := mp.Parts[1]; p.Section != 1 || p.Text != "" {
		t.Errorf("text section part = %+v, want section 1 without inline text", p)
	}
	// The delivery-status part keeps every field as written, in order.
	ds := mp.DeliveryStatus
	if ds == nil || len(ds.Recipients) != 1 {
		t.Fatalf("delivery status = %+v", ds)
	}
	if ds.Message[1] != (HeaderField{"X-Postfix-Queue-ID", "4Xk1Yz2b3Vz9tLp"}) {
		t.Errorf("per-message field = %+v", ds.Message[1])
	}
	var diag string
	for _, f := range ds.Recipients[0] {
		if f.Name == "Diagnostic-Code" {
			diag = f.Value
		}
	}
	if diag != "smtp; 550 5.1.1 <taro.yamada@customer.example.com>: Recipient address rejected: User unknown in virtual mailbox table" {
		t.Errorf("Diagnostic-Code = %q (folded line not joined, or type prefix lost)", diag)
	}
	if mp.Parts[2].Binary || !strings.Contains(mp.Parts[2].Text, "Status: 5.1.1") {
		t.Errorf("delivery-status text = %q", mp.Parts[2].Text)
	}
	// The original: its headers, and its body as an entity of its own.
	if mp.Original == nil || mp.Original.Source != "message/rfc822" || len(mp.Original.Headers) == 0 ||
		mp.Original.Headers[0].Name != "Return-Path" {
		t.Fatalf("original = %+v", mp.Original)
	}
	inner := mp.Parts[4]
	if !inner.InOriginal || inner.Depth != 2 || inner.Section != 0 || inner.Binary || strings.TrimSpace(inner.Text) == "" {
		t.Errorf("original body part = %+v", inner)
	}
}

func TestInspectMessageAttachments(t *testing.T) {
	// A DMARC report as plain XML: read as the report and shown as text.
	xml := dmarcXML(dmarcRecordXML("192.0.2.1", "3", "fail", "fail", "example.jp", ""))
	mp := InspectMessage(dmarcMail("application/xml", "report.xml", []byte(xml)))
	if mp.DMARC == nil || mp.DMARC.OrgName != "receiver.example.net" {
		t.Fatalf("dmarc = %+v", mp.DMARC)
	}
	last := mp.Parts[len(mp.Parts)-1]
	if last.Role != PartRoleDMARCReport || last.Filename != "report.xml" || last.Binary || !strings.Contains(last.Text, "<feedback>") ||
		last.Extracted != "" {
		t.Errorf("xml report part = %+v", last)
	}

	// Zipped: read as the report, the archive itself is binary.
	mp = InspectMessage(dmarcMail("application/zip", "report.zip", zipped(t, "report.xml", xml)))
	last = mp.Parts[len(mp.Parts)-1]
	if mp.DMARC == nil || last.Role != PartRoleDMARCReport || !last.Binary || last.Text != "" || last.Extracted != xml {
		t.Errorf("zip report part = %+v, dmarc %v", last, mp.DMARC != nil)
	}

	// Any other attachment that reads as text is shown, whatever its type.
	mp = InspectMessage(dmarcMail("application/octet-stream", "notes.log", []byte("line 1\nline 2\n")))
	last = mp.Parts[len(mp.Parts)-1]
	if last.Role != PartRoleOther || last.Binary || last.Text != "line 1\nline 2\n" || last.Size != 14 {
		t.Errorf("text attachment part = %+v", last)
	}
	mp = InspectMessage(dmarcMail("image/png", "a.png", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")))
	if last = mp.Parts[len(mp.Parts)-1]; !last.Binary || last.Text != "" {
		t.Errorf("binary attachment part = %+v", last)
	}
}

func TestInspectMessageBroken(t *testing.T) {
	mp := InspectMessage([]byte("not a mail at all"))
	if mp == nil {
		t.Fatal("nil result")
	}
	for _, p := range mp.Parts {
		if p.Role == PartRoleDeliveryStatus {
			t.Errorf("unexpected part %+v", p)
		}
	}
}
