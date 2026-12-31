package mail

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime/quotedprintable"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
	"github.com/emersion/go-message/textproto"

	_ "github.com/emersion/go-message/charset" // Register legacy mail charsets.
)

const (
	mimeDepth          = 32
	maxParts           = 1000
	maxTextBytes       = 16 << 20
	maxHeaderBytes     = 1 << 20
	maxListed          = 100
	maxAttachmentBytes = 20 << 20
	maxNameLength      = 200
	plainShare         = 3 // The HTML version wins when it is more than this many times longer.
	formatPlain        = "plain"
	formatHTML         = "html"
)

type Attachment struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
	contentID   string
	Size        int64 `json:"size"`
	Number      int   `json:"number"`
	Embedded    bool  `json:"embedded,omitempty"`
}

type LinkedPicture struct {
	url         string
	Host        string `json:"host"`
	Description string `json:"description,omitempty"`
	Number      int    `json:"number"`
}

type Message struct {
	Incomplete     bool            `json:"-"`
	HTMLBody       string          `json:"-"`
	From           []string        `json:"from"`
	To             []string        `json:"to"`
	Cc             []string        `json:"cc"`
	Subject        string          `json:"subject"`
	Body           string          `json:"body"`
	Format         string          `json:"format,omitempty"          jsonschema:"version the body was taken from"`
	OtherFormat    string          `json:"other_format,omitempty"    jsonschema:"version also in the mail"`
	Attachments    []Attachment    `json:"attachments"`
	LinkedPictures []LinkedPicture `json:"linked_pictures,omitempty"`
	BodyLength     int             `json:"body_length"               jsonschema:"bytes of the whole body"`
	NextOffset     int             `json:"next_offset,omitempty"     jsonschema:"offset of the next part"`
	SenderVerified bool            `json:"sender_verified"`
	Truncated      bool            `json:"truncated"`
}

// ReadOptions selects which version and which part of a body to return.
type ReadOptions struct {
	Format string
	Offset int
	Limit  int
}

type Envelope struct {
	From       string
	Recipients []string
}

// Inspect returns a whole message for the approval page and for forwarding. Body is the
// plain-text version when there is one. HTMLBody holds any distinct HTML text.
func Inspect(raw []byte) (Message, error) {
	found, err := parseMessage(raw, 0)
	if err != nil {
		return Message{}, err
	}

	msg := found.msg

	msg.Body = validText(found.body.plain)
	if found.body.plain != found.body.html {
		msg.HTMLBody = validText(found.body.html)
	}
	msg.BodyLength = len(msg.Body)

	return msg, nil
}

// Read returns the version of a message that says most, or the one asked for, in parts.
func Read(raw []byte, opts ReadOptions) (Message, error) {
	found, err := parseMessage(raw, 0)
	if err != nil {
		return Message{}, err
	}

	msg := found.msg

	text, err := found.body.choose(opts.Format, &msg)
	if err != nil {
		return Message{}, err
	}

	text = validText(text)
	if opts.Offset < 0 || opts.Offset > len(text) {
		return Message{}, ErrInput
	}

	msg.BodyLength = len(text)
	for opts.Offset > 0 && opts.Offset < len(text) && !utf8.RuneStart(text[opts.Offset]) {
		opts.Offset--
	}

	msg.Body, msg.Truncated = capBody(text[opts.Offset:], opts.Limit)
	if msg.Truncated {
		msg.NextOffset = opts.Offset + len(msg.Body)
	}

	return msg, nil
}

// ReadAttachment returns the attachment or embedded picture with the number Read gave it.
func ReadAttachment(raw []byte, number int) (Attachment, []byte, error) {
	found, err := parseMessage(raw, number)
	if err != nil {
		return Attachment{}, nil, err
	}

	if number < 1 || number > len(found.msg.Attachments) {
		return Attachment{}, nil, ErrNoAttachment
	}

	attachment := found.msg.Attachments[number-1]
	if attachment.Size > maxAttachmentBytes {
		return attachment, nil, ErrFileSize
	}

	return attachment, found.content, nil
}

// LinkedPictureURL returns the address of the linked picture with the number Read gave it.
func LinkedPictureURL(raw []byte, number int) (LinkedPicture, string, error) {
	found, err := parseMessage(raw, 0)
	if err != nil {
		return LinkedPicture{}, "", err
	}

	if number < 1 || number > len(found.msg.LinkedPictures) {
		return LinkedPicture{}, "", ErrNoAttachment
	}

	picture := found.msg.LinkedPictures[number-1]

	return picture, picture.url, nil
}

type parsedMessage struct {
	body    bodyPart
	content []byte // Content of the wanted attachment.
	msg     Message
}

func parseMessage(raw []byte, wanted int) (*parsedMessage, error) {
	if oversizedHeader(raw) {
		return nil, ErrTooLarge
	}

	entity, err := message.Read(bytes.NewReader(raw))
	if !readableEntity(entity, err) {
		return nil, ErrInput
	}

	header := mail.Header{Header: entity.Header}

	subject, err := header.Subject()
	if err != nil {
		subject = header.Get("Subject")
	}

	walk := &walker{wanted: wanted, attachments: []Attachment{}}

	body, err := walk.part(entity, 0)
	if err != nil {
		return nil, err
	}

	linked := walk.placePictures()

	return &parsedMessage{body: body, content: walk.content, msg: Message{
		From: displayAddresses(&header, "From"), To: displayAddresses(&header, "To"),
		Cc: displayAddresses(&header, "Cc"), Subject: subject,
		Attachments:    walk.attachments[:min(len(walk.attachments), maxListed)],
		LinkedPictures: linked, SenderVerified: senderVerified(&header),
		Incomplete: walk.incomplete || len(walk.attachments) > maxListed,
	}}, nil
}

// oversizedHeader reports a header block that would need far more memory to parse than the
// mail itself. Every part starts with a boundary line, and boundaries start with two dashes.
// Other lines can too, but only header lines are counted after them.
func oversizedHeader(raw []byte) bool {
	size := 0
	inHeader := true

	for len(raw) > 0 {
		line, rest, _ := bytes.Cut(raw, []byte("\n"))
		length := len(raw) - len(rest)
		raw = rest

		if inHeader && headerLine(line) {
			size += length
			if size > maxHeaderBytes {
				return true
			}

			continue
		}

		inHeader, size = bytes.HasPrefix(line, []byte("--")), 0
	}

	return false
}

func headerLine(line []byte) bool {
	if len(bytes.TrimRight(line, "\r")) == 0 {
		return false
	}

	if line[0] == ' ' || line[0] == '\t' {
		return true
	}

	key, _, found := bytes.Cut(line, []byte(":"))

	return found && !bytes.ContainsFunc(bytes.TrimSpace(key), func(char rune) bool {
		return char <= ' ' || char > '~'
	})
}

func readableEntity(entity *message.Entity, err error) bool {
	return entity != nil &&
		(err == nil || message.IsUnknownCharset(err) || message.IsUnknownEncoding(err))
}

func displayAddresses(header *mail.Header, name string) []string {
	addrs, err := header.AddressList(name)
	if err != nil {
		return []string{header.Get(name)}
	}

	result := make([]string, 0, len(addrs))
	for _, addr := range addrs {
		// String would encode a name with other letters than ASCII again.
		address := (&mail.Address{Address: addr.Address}).String()
		if addr.Name != "" {
			address = strconv.QuoteToGraphic(addr.Name) + " " + address
		}

		result = append(result, address)
	}

	return result
}

// bodyPart holds the text of a part as each version of the mail shows it. A part without
// alternatives belongs to both.
type bodyPart struct {
	plain           string
	html            string
	hasPlain        bool
	hasHTML         bool
	hasAlternatives bool // The two versions can have identical visible text.
}

// choose returns the wanted version, or without one the version that says most.
func (body bodyPart) choose(format string, msg *Message) (string, error) {
	switch format {
	case "", formatPlain, formatHTML:
	default:
		return "", ErrInput
	}

	if !body.hasAlternatives {
		if body.hasHTML {
			msg.Format = formatHTML
		} else if body.hasPlain {
			msg.Format = formatPlain
		}

		return body.plain, nil
	}

	if format == "" {
		format = formatPlain
		if len(strings.TrimSpace(body.plain))*plainShare < len(body.html) {
			format = formatHTML
		}
	}

	msg.Format = format
	if format == formatHTML {
		msg.OtherFormat = formatPlain

		return body.html, nil
	}

	msg.OtherFormat = formatHTML

	return body.plain, nil
}

// walker reads the parts of one message.
type walker struct {
	attachments []Attachment
	pictures    []htmlPicture
	content     []byte // Content of the wanted attachment.
	wanted      int
	incomplete  bool // More files or pictures than are listed.
	parts       int
	textBytes   int64
}

//nolint:gocyclo // Every check of a part belongs together.
func (walk *walker) part(entity *message.Entity, depth int) (bodyPart, error) {
	if depth > mimeDepth {
		return bodyPart{}, ErrUnsafe
	}

	walk.parts++
	if walk.parts > maxParts {
		return bodyPart{}, ErrTooLarge
	}

	mediaType, params, err := entity.Header.ContentType()
	if err != nil {
		return bodyPart{}, ErrInput
	}

	disposition, filenameParams, err := entity.Header.ContentDisposition()
	if err != nil && entity.Header.Has("Content-Disposition") {
		return bodyPart{}, ErrInput
	}

	name := filenameParams["filename"]
	if name == "" {
		name = params["name"]
	}

	if disposition == "attachment" || name != "" {
		return bodyPart{}, walk.attachment(entity, name, mediaType, disposition)
	}

	if parts := entity.MultipartReader(); parts != nil {
		return walk.multipart(parts, mediaType == "multipart/alternative", depth)
	}

	if mediaType != "text/plain" && mediaType != "text/html" {
		return bodyPart{}, walk.attachment(entity, name, mediaType, disposition)
	}

	content, err := io.ReadAll(io.LimitReader(entity.Body, maxTextBytes-walk.textBytes+1))
	if err != nil {
		return bodyPart{}, ErrInput
	}

	walk.textBytes += int64(len(content))
	if walk.textBytes > maxTextBytes {
		return bodyPart{}, ErrTooLarge
	}

	if mediaType == "text/plain" {
		text := string(content)

		return bodyPart{plain: text, html: text, hasPlain: true}, nil
	}

	text, pictures, err := visibleHTML(content)
	if err != nil {
		return bodyPart{}, err
	}

	walk.pictures = append(walk.pictures, pictures...)

	return bodyPart{plain: text, html: text, hasHTML: true}, nil
}

func (walk *walker) attachment(
	entity *message.Entity,
	name, mediaType, disposition string,
) error {
	found := Attachment{
		Name: shorten(name), Type: mediaType, Number: len(walk.attachments) + 1,
		contentID: strings.Trim(strings.TrimSpace(entity.Header.Get("Content-Id")), "<>"),
	}
	found.Embedded = disposition != "attachment" && found.contentID != "" &&
		strings.HasPrefix(mediaType, "image/")

	if found.Number == walk.wanted {
		content, err := io.ReadAll(io.LimitReader(entity.Body, maxAttachmentBytes+1))
		if err != nil {
			return ErrInput
		}

		walk.content = content
	}

	size, err := io.Copy(io.Discard, entity.Body)
	if err != nil {
		return ErrInput
	}

	found.Size = size
	if found.Number == walk.wanted {
		found.Size += int64(len(walk.content))
	}

	walk.attachments = append(walk.attachments, found)

	return nil
}

//nolint:gocyclo // The versions are joined while the parts are read.
func (walk *walker) multipart(
	parts message.MultipartReader,
	alternative bool,
	depth int,
) (bodyPart, error) {
	var (
		result       bodyPart
		plains, html []string
	)

	for {
		part, err := parts.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}

		if !readableEntity(part, err) {
			return bodyPart{}, ErrInput
		}

		body, err := walk.part(part, depth+1)
		if err != nil {
			return bodyPart{}, err
		}

		// A blank text part must not win over the HTML part beside it.
		if strings.TrimSpace(body.plain) == "" && strings.TrimSpace(body.html) == "" {
			continue
		}

		if !alternative || (body.hasPlain && (len(plains) == 0 || !body.hasHTML)) {
			plains = append(plains, body.plain)
		}

		if !alternative || body.hasHTML {
			html = append(html, body.html)
		}

		// A single mixed child can contain both formats in the same version.
		distinct := (result.hasPlain && body.hasHTML) || (result.hasHTML && body.hasPlain)
		result.hasAlternatives = result.hasAlternatives || body.hasAlternatives ||
			(alternative && distinct)
		result.hasPlain = result.hasPlain || body.hasPlain
		result.hasHTML = result.hasHTML || body.hasHTML
	}

	result.plain = strings.Join(plains, "\n\n")
	result.html = strings.Join(html, "\n\n")

	switch {
	case len(plains) == 0:
		result.plain = result.html
	case len(html) == 0:
		result.html = result.plain
	}

	return result, nil
}

// placePictures numbers the pictures the HTML shows. Those inside the mail join its
// attachments, and linked ones are returned.
func (walk *walker) placePictures() []LinkedPicture {
	var linked []LinkedPicture

	seen := make(map[string]int)

	for _, picture := range walk.pictures {
		if id, embedded := strings.CutPrefix(picture.source, "cid:"); embedded {
			walk.describe(id, picture.description)

			continue
		}

		if picture.data != nil {
			walk.embed(picture)

			continue
		}

		target, err := url.Parse(picture.source)
		if err != nil || target.Hostname() == "" ||
			(target.Scheme != "" && target.Scheme != "https" && target.Scheme != "http") {
			continue
		}

		if target.Scheme == "" {
			target.Scheme = "https"
		}

		index, known := seen[target.String()]
		if known {
			if linked[index].Description == "" {
				linked[index].Description = picture.description
			}

			continue
		}

		if len(linked) == maxListed {
			walk.incomplete = true

			continue
		}

		seen[target.String()] = len(linked)
		linked = append(linked, LinkedPicture{
			Number: len(linked) + 1, Host: shorten(target.Hostname()),
			Description: picture.description, url: target.String(),
		})
	}

	return linked
}

func (walk *walker) describe(id, description string) {
	unescaped, err := url.PathUnescape(id)
	if err == nil {
		id = unescaped
	}

	for i := range walk.attachments {
		if walk.attachments[i].contentID == id && id != "" {
			walk.attachments[i].Embedded = true
			if walk.attachments[i].Description == "" {
				walk.attachments[i].Description = description
			}
		}
	}
}

func (walk *walker) embed(picture htmlPicture) {
	if len(walk.attachments) >= maxListed {
		walk.incomplete = true

		return
	}

	data := bytes.TrimRight(bytes.Join(bytes.Fields(picture.data), nil), "=")
	found := Attachment{
		Type: picture.source, Description: picture.description, Embedded: true,
		Number: len(walk.attachments) + 1,
		Size:   int64(base64.RawStdEncoding.DecodedLen(len(data))),
	}

	if found.Number == walk.wanted {
		// What can be decoded of damaged data shows whether it is a picture.
		content := make([]byte, found.Size)
		size, _ := base64.RawStdEncoding.Decode(content, data) //nolint:errcheck // See above.
		walk.content = content[:size]
	}

	walk.attachments = append(walk.attachments, found)
}

func shorten(text string) string {
	text = validText(strings.Join(strings.Fields(text), " "))

	count := 0
	for i := range text {
		if count == maxNameLength {
			return text[:i] + "…"
		}
		count++
	}

	return text
}

func validText(text string) string {
	return strings.ToValidUTF8(text, "\uFFFD")
}

// capBody cuts a long body, at the end of a line if there is one in its second half.
func capBody(body string, limit int) (string, bool) {
	if limit <= 0 || len(body) <= limit {
		return body, false
	}

	for limit > 0 && !utf8.RuneStart(body[limit]) {
		limit--
	}

	if limit == 0 {
		_, limit = utf8.DecodeRuneInString(body)
	}

	const half = 2
	if line := strings.LastIndexByte(body[:limit], '\n') + 1; line > limit/half {
		limit = line
	}

	return body[:limit], true
}

// SMTPEnvelope rejects ambiguous header sets and payloads SMTP DATA would rewrite.
func SMTPEnvelope(raw []byte) (Envelope, error) {
	entity, err := message.Read(bytes.NewReader(raw))
	if err != nil || !canonicalSMTP(raw) {
		return Envelope{}, ErrInput
	}

	header := mail.Header{Header: entity.Header}
	err = validateSendHeaders(&header)
	if err != nil {
		return Envelope{}, err
	}

	from, err := header.AddressList("From")
	if err != nil || len(from) != 1 || !safeAddress(from[0].Address) {
		return Envelope{}, ErrInput
	}

	result := Envelope{From: from[0].Address}

	for _, name := range []string{"To", "Cc"} {
		if strings.TrimSpace(header.Get(name)) == "" {
			continue
		}

		recipients, err := header.AddressList(name)
		if err != nil {
			return Envelope{}, ErrInput
		}

		for _, addr := range recipients {
			if !safeAddress(addr.Address) {
				return Envelope{}, ErrInput
			}

			result.Recipients = append(result.Recipients, addr.Address)
		}
	}

	if len(result.Recipients) == 0 {
		return Envelope{}, ErrInput
	}

	return result, nil
}

func validateSendHeaders(header *mail.Header) error {
	fields := header.Fields()
	seen := make(map[string]bool)

	for fields.Next() {
		name := strings.ToLower(fields.Key())
		switch {
		case name == "bcc", strings.HasPrefix(name, "resent-"):
			return ErrUnsafe
		case name == "from", name == "to", name == "cc", name == "subject",
			name == "sender", name == "content-type", name == "content-transfer-encoding":
			if seen[name] {
				return ErrUnsafe
			}

			seen[name] = true
		}
	}

	return nil
}

func canonicalSMTP(raw []byte) bool {
	if !bytes.HasSuffix(raw, []byte("\r\n")) || bytes.IndexByte(raw, 0) >= 0 {
		return false
	}

	for i, char := range raw {
		if char == '\r' && (i+1 == len(raw) || raw[i+1] != '\n') {
			return false
		}

		if char == '\n' && (i == 0 || raw[i-1] != '\r') {
			return false
		}
	}

	return true
}

func safeAddress(addr string) bool {
	return !strings.ContainsAny(addr, "<>") && !strings.ContainsFunc(addr, unicode.IsControl)
}

type Compose struct {
	Subject  string   `json:"subject"`
	BodyText string   `json:"body_text"`
	To       []string `json:"to"`
	Cc       []string `json:"cc,omitempty"`
}

func Build(from string, input Compose, reply []byte) ([]byte, []string, error) {
	if strings.ContainsFunc(input.Subject, unicode.IsControl) ||
		len(input.BodyText) > maxMessageBytes {
		return nil, nil, ErrInput
	}

	fromAddr, err := parseAddress(from)
	if err != nil {
		return nil, nil, err
	}

	var header mail.Header
	header.SetAddressList("From", []*mail.Address{fromAddr})
	header.SetSubject(input.Subject)
	header.SetDate(time.Now())

	err = header.GenerateMessageIDWithHostname(
		fromAddr.Address[strings.LastIndexByte(fromAddr.Address, '@')+1:],
	)
	if err != nil {
		return nil, nil, ErrInput
	}

	if len(reply) > 0 {
		err = setReplyHeaders(&header, reply)
		if err != nil {
			return nil, nil, err
		}
	}

	recipients, err := setRecipients(&header, input.To, input.Cc)
	if err != nil {
		return nil, nil, err
	}

	raw, err := writePlainMessage(&header, input.BodyText)

	return raw, recipients, err
}

func parseAddress(raw string) (*mail.Address, error) {
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return nil, ErrInput
	}

	addr, err := mail.ParseAddress(raw)
	if err != nil || !safeAddress(addr.Address) {
		return nil, ErrInput
	}

	return addr, nil
}

func setRecipients(header *mail.Header, to, cc []string) ([]string, error) {
	var recipients []string

	for _, group := range []struct {
		name  string
		addrs []string
	}{{"To", to}, {"Cc", cc}} {
		var addrs []*mail.Address
		for _, raw := range group.addrs {
			addr, err := parseAddress(raw)
			if err != nil {
				return nil, err
			}

			addrs = append(addrs, addr)
			recipients = append(recipients, addr.Address)
		}

		if len(addrs) != 0 {
			header.SetAddressList(group.name, addrs)
		}
	}

	return recipients, nil
}

func setReplyHeaders(header *mail.Header, raw []byte) error {
	entity, err := message.Read(bytes.NewReader(raw))
	if !readableEntity(entity, err) {
		return ErrInput
	}

	parent := mail.Header{Header: entity.Header}

	id, err := parent.MessageID()
	if err != nil || id == "" || strings.ContainsFunc(id, unicode.IsControl) {
		return ErrInput
	}

	refs, err := parent.MsgIDList("References")
	if err != nil {
		return ErrInput
	}
	if len(refs) == 0 {
		refs, err = parent.MsgIDList("In-Reply-To")
		if err != nil {
			return ErrInput
		}
	}

	if !slices.Contains(refs, id) {
		refs = append(refs, id)
	}

	header.SetMsgIDList("In-Reply-To", []string{id})
	header.SetMsgIDList("References", refs)

	return nil
}

func writePlainMessage(header *mail.Header, body string) ([]byte, error) {
	header.Set("MIME-Version", "1.0")
	header.SetContentType("text/plain", map[string]string{"charset": "utf-8"})
	header.Set("Content-Transfer-Encoding", "quoted-printable")

	var raw bytes.Buffer
	err := textproto.WriteHeader(&raw, header.Header.Header)
	if err != nil {
		return nil, ErrInput
	}

	body = strings.ReplaceAll(body, "\r\n", "\n")

	body = strings.ReplaceAll(body, "\r", "\n")
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}

	writer := quotedprintable.NewWriter(&raw)
	_, err = io.WriteString(writer, body)
	if err != nil {
		return nil, ErrInput
	}

	if writer.Close() != nil {
		return nil, ErrInput
	}

	if raw.Len() > maxMessageBytes {
		return nil, ErrTooLarge
	}

	return raw.Bytes(), nil
}
