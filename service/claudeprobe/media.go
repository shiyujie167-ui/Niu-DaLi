package claudeprobe

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"strings"
)

// digitRows draws each digit on a grid of five columns and seven rows, one row
// per number, so that a test image can hold a code no text layer mentions.
var digitRows = [10][7]byte{
	{0x0e, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0e},
	{0x04, 0x0c, 0x04, 0x04, 0x04, 0x04, 0x0e},
	{0x0e, 0x11, 0x01, 0x02, 0x04, 0x08, 0x1f},
	{0x1f, 0x02, 0x04, 0x02, 0x01, 0x11, 0x0e},
	{0x02, 0x06, 0x0a, 0x12, 0x1f, 0x02, 0x02},
	{0x1f, 0x10, 0x1e, 0x01, 0x01, 0x11, 0x0e},
	{0x06, 0x08, 0x10, 0x1e, 0x11, 0x11, 0x0e},
	{0x1f, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	{0x0e, 0x11, 0x11, 0x0e, 0x11, 0x11, 0x0e},
	{0x0e, 0x11, 0x11, 0x0f, 0x01, 0x02, 0x0c},
}

// digitCells lists the filled cells of a code, six columns per digit.
func digitCells(code string) []image.Point {
	var cells []image.Point
	for i, digit := range code {
		for row, bits := range digitRows[digit-'0'] {
			for column := range 5 {
				if bits>>(4-column)&1 == 1 {
					cells = append(cells, image.Pt(i*6+column, row))
				}
			}
		}
	}
	return cells
}

func randomDigits(count int) string {
	var code strings.Builder
	for range count {
		code.WriteByte(byte('0' + rand.IntN(10)))
	}
	return code.String()
}

// digitsPNG draws a code in black on white.
func digitsPNG(code string, width, height int) []byte {
	picture := image.NewPaletted(image.Rect(0, 0, width, height), color.Palette{color.White, color.Black})
	size := width / (len(code)*6 + 4)
	origin := image.Pt(2*size, (height-7*size)/2)
	for _, cell := range digitCells(code) {
		corner := origin.Add(cell.Mul(size))
		for y := range size {
			for x := range size {
				picture.SetColorIndex(corner.X+x, corner.Y+y, 1)
			}
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, picture); err != nil {
		return nil
	}
	return encoded.Bytes()
}

func imageBlock(mediaType string, data []byte) map[string]any {
	return map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": mediaType, "data": base64.StdEncoding.EncodeToString(data)}}
}

// codesPDF is a document of two pages: one code is text, the other a drawing
// that only a reader who sees the page can make out.
func codesPDF(written, drawn string) []byte {
	var drawing strings.Builder
	for _, cell := range digitCells(drawn) {
		fmt.Fprintf(&drawing, "%d %d 12 12 re\n", 72+cell.X*12, 500-cell.Y*12)
	}
	drawing.WriteString("f")
	pages := []string{"BT /F1 20 Tf 72 700 Td (Page one. The written code is " + written + ".) Tj ET", drawing.String()}

	objects := []string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>"}
	for page := range pages {
		objects = append(objects, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R /Resources << /Font << /F1 7 0 R >> >> >>", page+5))
	}
	for _, content := range pages {
		objects = append(objects, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content))
	}
	objects = append(objects, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")

	var file, table strings.Builder
	file.WriteString("%PDF-1.4\n")
	for i, object := range objects {
		fmt.Fprintf(&table, "%010d 00000 n \n", file.Len())
		fmt.Fprintf(&file, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	start := file.Len()
	fmt.Fprintf(&file, "xref\n0 %d\n0000000000 65535 f \n%strailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, table.String(), len(objects)+1, start)
	return []byte(file.String())
}
