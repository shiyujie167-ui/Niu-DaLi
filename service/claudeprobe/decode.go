package claudeprobe

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

const (
	maxDecodedSignatures = 20
	maxSignatureFields   = 80
)

// Where signatures of Claude 5.0 and older models name their model and their
// signing time. Newer models encrypt both.
const (
	signedModelPath = "2.1.6"
	signedAtPath    = "2.1.21"
)

// Signature is what a thinking signature shows without Anthropic's key. The
// format is not documented, so none of this proves or disproves anything alone.
type Signature struct {
	Digest     string           `json:"digest"` // short SHA-256, to compare signatures
	Preview    string           `json:"preview"`
	Characters int              `json:"characters"`
	Bytes      int              `json:"bytes"`
	Format     string           `json:"format"` // native, protobuf, opaque or invalid
	Model      string           `json:"model,omitempty"`
	SignedAt   int64            `json:"signed_at,omitempty"` // Unix seconds
	Sealed     int              `json:"sealed"`              // bytes of the longest encrypted field
	Entropy    float64          `json:"entropy"`             // bits per byte of that field
	Repeated   bool             `json:"repeated"`
	Added      int              `json:"added,omitempty"`      // bytes that a relay put behind the signature
	Generation string           `json:"generation,omitempty"` // readable or encrypted, for the native format
	Matches    []Item           `json:"matches,omitempty"`    // the fields next to those of genuine signatures
	Fields     []SignatureField `json:"fields"`

	nonce  string
	values map[string]string // the numbers and texts among the fields by their path
}

// SignatureField is one protobuf field, named by its path of field numbers.
type SignatureField struct {
	Path  string `json:"path"`
	Kind  string `json:"kind"` // number, text, bytes or message
	Size  int    `json:"size"`
	Value string `json:"value,omitempty"`
}

var pastedSignature = regexp.MustCompile(`\\*"signature\\*"\s*:\s*\\*"([^"\\]+)`)

// DecodeSignatures reads the signatures in pasted text: an API reply, an event
// stream, or bare signatures separated by spaces or lines.
func DecodeSignatures(text string) []*Signature {
	var found []string
	for _, match := range pastedSignature.FindAllStringSubmatch(text, -1) {
		found = append(found, match[1])
	}
	if len(found) == 0 && !strings.ContainsAny(text, "{}") {
		found = strings.Fields(text)
	}
	signatures := make([]*Signature, 0, min(len(found), maxDecodedSignatures))
	for _, value := range found[:min(len(found), maxDecodedSignatures)] {
		signature := decodeSignature(value)
		signature.Matches = signature.compare(signedRequest{deviation: StatusWarn})
		for _, earlier := range signatures {
			signature.Repeated = signature.Repeated || signature.sameAs(earlier)
		}
		signatures = append(signatures, signature)
	}
	return signatures
}

// sameAs reports whether two signatures come from one encryption, which draws a
// new nonce every time.
func (s *Signature) sameAs(other *Signature) bool {
	return s.Digest == other.Digest || (s.nonce != "" && s.nonce == other.nonce)
}

func decodeSignature(text string) *Signature {
	// Relays append data of their own, in a second part after a dot or behind the
	// last field.
	own, _, _ := strings.Cut(text, ".")
	raw := decodeBase64(own)
	sum := sha256.Sum256([]byte(text))
	signature := &Signature{
		Digest: hex.EncodeToString(sum[:6]), Preview: text[:min(len(text), 48)],
		Characters: len(text), Bytes: len(raw), Format: "invalid", Fields: []SignatureField{}, values: map[string]string{},
	}
	if len(raw) == 0 {
		return signature
	}
	signature.Format = "opaque"
	sealed := raw
	length := signatureLength(raw)
	signature.Added = len(raw) - length + len(text) - len(own)
	if fields, ok := protobufFields(raw[:length], "", 0); ok {
		signature.Format, signature.Fields = "protobuf", fields
		sealed = sealedField(fields)
		for _, field := range fields {
			if _, seen := signature.values[field.Path]; !seen && (field.Kind == "number" || field.Kind == "text") {
				signature.values[field.Path] = field.Value
			}
			switch {
			case field.Path == "2.2" && field.Size == 12:
				signature.Format, signature.nonce = "native", field.Value
			case field.Path == signedModelPath && field.Kind == "text":
				signature.Model = field.Value
			case field.Path == signedAtPath && field.Kind == "number":
				signature.SignedAt, _ = strconv.ParseInt(field.Value, 10, 64)
			}
		}
	}
	if signature.Format == "native" {
		signature.Generation = generationEncrypted
		if signature.Model != "" || signature.SignedAt > 0 {
			signature.Generation = generationReadable
		}
	}
	signature.Sealed, signature.Entropy = len(sealed), entropy(sealed)
	for i, field := range signature.Fields {
		if len(field.Value) > 64 {
			signature.Fields[i].Value = field.Value[:64] + "…"
		}
	}
	return signature
}

// signatureLength is where a signature itself ends. Anthropic writes the fields
// 1 to 3, the second one holding everything else, and what follows was added. It
// is the whole length for data that is not laid out like this.
func signatureLength(raw []byte) int {
	at, complete := 0, false
	for at < len(raw) {
		tag, tagSize := binary.Uvarint(raw[at:])
		if tagSize <= 0 || tag>>3 < 1 || tag>>3 > 3 || tag&7 != 0 && tag&7 != 2 {
			break
		}
		value, valueSize := binary.Uvarint(raw[at+tagSize:])
		end := at + tagSize + valueSize
		if valueSize <= 0 || tag&7 == 2 && value > uint64(len(raw)-end) {
			break
		}
		if tag&7 == 2 {
			end += int(value)
			complete = complete || tag>>3 == 2
		}
		at = end
	}
	if !complete {
		return len(raw)
	}
	return at
}

// sealedField is the longest field of bytes: the encrypted part of a signature.
func sealedField(fields []SignatureField) []byte {
	var sealed []byte
	for _, field := range fields {
		if field.Kind == "bytes" && field.Size > len(sealed) {
			sealed, _ = hex.DecodeString(field.Value)
		}
	}
	return sealed
}

// sealedOffset is the middle of the encrypted field of a signature, or of the
// whole signature when its layout cannot be read.
func sealedOffset(raw []byte) int {
	fields, ok := protobufFields(raw[:signatureLength(raw)], "", 0)
	if !ok {
		return len(raw) / 2
	}
	sealed := sealedField(fields)
	at := bytes.Index(raw, sealed)
	if len(sealed) == 0 || at < 0 {
		return len(raw) / 2
	}
	return at + len(sealed)/2
}

// decodeBase64 accepts every base64 variant and returns nil for other text.
func decodeBase64(text string) []byte {
	text = strings.TrimRight(strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimSpace(text)), "=")
	raw, err := base64.RawStdEncoding.DecodeString(text)
	if err != nil {
		return nil
	}
	return raw
}

// protobufFields lists the fields of a protobuf message without its schema.
// Byte fields that are messages themselves are listed with their own fields.
func protobufFields(raw []byte, parent string, depth int) ([]SignatureField, bool) {
	var fields []SignatureField
	for len(raw) > 0 {
		tag, size := binary.Uvarint(raw)
		if size <= 0 || tag>>3 == 0 || tag>>3 > 64 || len(fields) > maxSignatureFields {
			return nil, false
		}
		raw = raw[size:]
		field := SignatureField{Path: strings.TrimPrefix(fmt.Sprintf("%s.%d", parent, tag>>3), ".")}
		switch tag & 7 {
		case 0:
			value, size := binary.Uvarint(raw)
			if size <= 0 {
				return nil, false
			}
			field.Kind, field.Size, field.Value = "number", size, fmt.Sprint(value)
			raw = raw[size:]
		case 2:
			length, size := binary.Uvarint(raw)
			if size <= 0 || length > uint64(len(raw)-size) {
				return nil, false
			}
			content := raw[size : size+int(length)]
			raw = raw[size+int(length):]
			field.Kind, field.Size, field.Value = "bytes", len(content), hex.EncodeToString(content)
			// Nonces and keys have these sizes, and can look like a message by chance.
			sealed := len(content) == 12 || len(content) == 48
			if nested, ok := protobufFields(content, field.Path, depth+1); ok && depth < 3 && len(content) > 0 && !sealed {
				field.Kind, field.Value = "message", ""
				fields = append(append(fields, field), nested...)
				continue
			}
			if isPrintable(content) {
				field.Kind, field.Value = "text", string(content)
			}
		case 1, 5:
			width := map[uint64]int{1: 8, 5: 4}[tag&7]
			if len(raw) < width {
				return nil, false
			}
			field.Kind, field.Size, field.Value = "bytes", width, hex.EncodeToString(raw[:width])
			raw = raw[width:]
		default:
			return nil, false
		}
		fields = append(fields, field)
	}
	return fields, true
}

func isPrintable(content []byte) bool {
	for _, char := range content {
		if char < 0x20 || char > 0x7e {
			return false
		}
	}
	return len(content) >= 4
}

// entropy is close to 8 bits per byte for long encrypted data, and well below
// that for text.
func entropy(content []byte) float64 {
	var counts [256]int
	for _, char := range content {
		counts[char]++
	}
	bits := 0.0
	for _, count := range counts {
		if count > 0 {
			share := float64(count) / float64(len(content))
			bits -= share * math.Log2(share)
		}
	}
	return math.Round(bits*100) / 100
}
