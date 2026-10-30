package mailengine

import (
	"bytes"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
)

// MessageParts is the reading of a raw message for display (the mail
// detail screen): every MIME entity in tree order with its content when it
// reads as text, and the machine-readable parts decoded field by field with
// the names and values as the notice wrote them. It follows the rules of
// ParsedMessage.walk (the first delivery-status part, the first embedded
// original, the first DMARC report; the text and HTML sections counted the
// same way) so that what is shown is what the classifier and the extractor
// read, but it is computed apart from them and never feeds them.
type MessageParts struct {
	Parts          []MessagePart
	DeliveryStatus *DeliveryStatusFields
	Original       *OriginalHeaders
	DMARC          *DMARCReport
}

// MessagePart is one MIME entity. Depth is 0 for the message itself and
// grows by one per multipart or embedded message; InOriginal marks the
// entities of the embedded original message. Size is the decoded length of
// a leaf body (0 for a container). Section is the number of the text or
// HTML section of the notice the part became (Role text / html, 1-based,
// numbered like TextSections / HTMLSections). Text is the decoded content
// of any other leaf that reads as text (Binary false; "" for a blank one).
// Extracted is the decompressed document of a zip or gzip DMARC report
// ("" for any other part).
type MessagePart struct {
	Depth       int
	InOriginal  bool
	ContentType string
	Charset     string
	Disposition string
	Filename    string
	Size        int
	Role        string
	Section     int
	Binary      bool
	Text        string
	Extracted   string
}

// Roles of a MessagePart: what the parser read it as.
const (
	PartRoleMultipart       = "multipart"        // a container
	PartRoleText            = "text"             // a text section of the notice
	PartRoleHTML            = "html"             // an HTML section of the notice
	PartRoleDeliveryStatus  = "delivery_status"  // the delivery-status part that was read
	PartRoleOriginalMessage = "original_message" // the embedded original message (its entities follow)
	PartRoleOriginalHeaders = "original_headers" // the headers of the original (text/rfc822-headers)
	PartRoleDMARCReport     = "dmarc_report"     // the DMARC aggregate report that was read
	PartRoleOther           = "other"            // anything else
)

// HeaderField is one "Name: value" field, unfolded, its name as written.
type HeaderField struct {
	Name  string
	Value string
}

// DeliveryStatusFields is the delivery-status part field by field: the
// per-message group and one group per recipient, in order.
type DeliveryStatusFields struct {
	Message    []HeaderField
	Recipients [][]HeaderField
}

// OriginalHeaders is the header block of the original message a notice
// returns, in order. Source is the media type it came from
// (message/rfc822, message/global or text/rfc822-headers).
type OriginalHeaders struct {
	Source  string
	Headers []HeaderField
}

// InspectMessage reads a raw message for display. It never panics and never
// returns nil; a part that cannot be read ends the walk with what was read
// so far.
func InspectMessage(raw []byte) (mp *MessageParts) {
	mp = &MessageParts{}
	// A panic in a decoder keeps whatever was read before it.
	defer func() { _ = recover() }()
	entity, err := readEntity(bytes.NewReader(raw))
	if entity == nil || (err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err)) {
		return mp
	}
	w := partsWalker{mp: mp}
	_ = w.walk(entity, 0, false)
	return mp
}

// partsWalker carries the section counters through InspectMessage.
type partsWalker struct {
	mp         *MessageParts
	text, html int
}

func (w *partsWalker) walk(e *message.Entity, depth int, inOriginal bool) error {
	ct, ctParams, err := e.Header.ContentType()
	if err != nil {
		ct = "text/plain"
		ctParams = map[string]string{"charset": paramFromRaw(e.Header.Get("Content-Type"), "charset")}
	}
	ct = strings.ToLower(ct)
	disp, _, _ := e.Header.ContentDisposition()
	ah := mail.AttachmentHeader{Header: e.Header}
	filename, _ := ah.Filename()
	if filename == "" {
		filename = ctParams["name"]
	}
	part := MessagePart{
		Depth: depth, InOriginal: inOriginal, ContentType: ct, Charset: strings.ToLower(ctParams["charset"]),
		Disposition: strings.ToLower(disp), Filename: filename, Role: PartRoleOther,
	}
	isAttachment := part.Disposition == "attachment"

	if strings.HasPrefix(ct, "multipart/") {
		part.Role = PartRoleMultipart
		w.mp.Parts = append(w.mp.Parts, part)
		mr := e.MultipartReader()
		if mr == nil {
			return nil
		}
		for {
			child, err := mr.NextPart()
			if err == io.EOF || child == nil {
				return nil
			}
			if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
				return err
			}
			if err := w.walk(child, depth+1, inOriginal); err != nil {
				return err
			}
		}
	}

	body, _ := readWhole(e.Body)
	part.Size = len(body)
	if (ct == "message/rfc822" || ct == "message/global") && !inOriginal && w.mp.Original == nil {
		inner, err := readEntity(bytes.NewReader(body))
		if inner != nil {
			part.Role = PartRoleOriginalMessage
			w.mp.Parts = append(w.mp.Parts, part)
			w.mp.Original = &OriginalHeaders{Source: ct, Headers: headerFieldList(inner.Header)}
			if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
				return nil
			}
			return w.walk(inner, depth+1, true)
		}
		// Not readable as a message: shown as its text below.
	}

	switch {
	case inOriginal:
	case ct == "message/delivery-status" && w.mp.DeliveryStatus == nil:
		part.Role = PartRoleDeliveryStatus
		w.mp.DeliveryStatus = deliveryStatusFields(body)
	case ct == "text/rfc822-headers" && w.mp.Original == nil:
		hdr, err := readEntity(bytes.NewReader(append(bytes.TrimLeft(body, "\r\n"), "\r\n\r\n"...)))
		if hdr != nil && (err == nil || message.IsUnknownCharset(err) || message.IsUnknownEncoding(err)) {
			part.Role = PartRoleOriginalHeaders
			w.mp.Original = &OriginalHeaders{Source: ct, Headers: headerFieldList(hdr.Header)}
		}
	case ct == "text/plain" && !isAttachment:
		if strings.TrimSpace(normalizeText(decodeBodyBytes(body, ctParams["charset"], false))) != "" {
			w.text++
			part.Role, part.Section = PartRoleText, w.text
		}
	case ct == "text/html" && !isAttachment:
		if htmlToText(normalizeText(decodeBodyBytes(body, ctParams["charset"], true))) != "" {
			w.html++
			part.Role, part.Section = PartRoleHTML, w.html
		}
	case !parserPartTypes[ct] && w.mp.DMARC == nil:
		// The parser tries every other part as a DMARC report, attachments
		// included (ParsedMessage.walk).
		if r, doc := readDMARCAttachment(body); r != nil {
			w.mp.DMARC = r
			part.Role = PartRoleDMARCReport
			if !bytes.Equal(doc, body) {
				part.Extracted, _ = partText("application/xml", "", doc)
			}
		}
	}
	// The sections are shown from their files (<key>-<n>.txt / .html);
	// every other leaf carries its content when it reads as text.
	if part.Section == 0 {
		part.Text, part.Binary = partText(ct, ctParams["charset"], body)
	}
	w.mp.Parts = append(w.mp.Parts, part)
	return nil
}

// parserPartTypes are the media types ParsedMessage.walk reads for what
// they are; a part of any other type is tried as a DMARC report.
var parserPartTypes = map[string]bool{
	"message/delivery-status": true, "text/rfc822-headers": true, "message/rfc822": true, "message/global": true,
	"text/plain": true, "text/html": true,
}

// partText decodes the body of a leaf part as text, whatever its media
// type: go-message converted a text/* part in a known charset already, a
// part of another type is converted from its charset parameter, and a body
// without a usable label is detected like a text section. The part is
// binary when the result is no valid UTF-8 or holds a NUL byte.
func partText(ct, charset string, body []byte) (string, bool) {
	var decoded []byte
	if strings.HasPrefix(ct, "text/") {
		decoded = decodeBodyBytes(body, charset, ct == "text/html")
	} else {
		decoded = decodeBytes(charset, body)
	}
	if !utf8.Valid(decoded) || bytes.IndexByte(decoded, 0) >= 0 {
		return "", true
	}
	return normalizeText(decoded), false
}

// headerFieldList lists every field of a header block in order, decoded
// where it can be (encoded words), its name as written.
func headerFieldList(h message.Header) []HeaderField {
	var out []HeaderField
	fields := h.Fields()
	for fields.Next() {
		val, err := fields.Text()
		if err != nil {
			val = fields.Value()
		}
		out = append(out, HeaderField{Name: fields.Key(), Value: foldSpace(val)})
	}
	return out
}

// deliveryStatusFields splits a delivery-status body into its field groups
// like parseDeliveryStatus (a group with Final-Recipient, Action or Status
// is a recipient), keeping every field and its name as written.
func deliveryStatusFields(body []byte) *DeliveryStatusFields {
	ds := &DeliveryStatusFields{}
	text := strings.ReplaceAll(string(body), "\r\n", "\n")
	for _, g := range dsGroupSplitRe.Split(strings.TrimSpace(text), -1) {
		fields := fieldList(g)
		if len(fields) == 0 {
			continue
		}
		recipient := false
		for _, f := range fields {
			switch strings.ToLower(f.Name) {
			case "final-recipient", "action", "status":
				recipient = recipient || f.Value != ""
			}
		}
		if recipient {
			ds.Recipients = append(ds.Recipients, fields)
		} else {
			ds.Message = append(ds.Message, fields...)
		}
	}
	if len(ds.Message) == 0 && len(ds.Recipients) == 0 {
		return nil
	}
	return ds
}

// fieldList parses "Name: value" lines with RFC 822 style folding, in order
// and with duplicates (parseFieldGroup keeps the first of each, lower-cased).
func fieldList(group string) []HeaderField {
	var out []HeaderField
	for line := range strings.SplitSeq(group, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if (line[0] == ' ' || line[0] == '\t') && len(out) > 0 {
			out[len(out)-1].Value += " " + strings.TrimSpace(line)
			continue
		}
		i := strings.IndexByte(line, ':')
		if i <= 0 {
			continue
		}
		out = append(out, HeaderField{Name: strings.TrimSpace(line[:i]), Value: strings.TrimSpace(line[i+1:])})
	}
	return out
}
