package main

import (
	"strings"

	"rsc.io/qr"
)

// qrQuiet is the quiet zone the QR standard asks for, in modules.
const qrQuiet = 4

// qrInk and qrPaper colour the code's dark and light modules: black on
// white as 256-colour indexes from the colour cube (16 and 231, exactly
// #000000 and #ffffff, which no terminal theme recolours), so the code
// reads the same in a dark terminal and a light one.
const (
	qrInk   = "\x1b[38;5;16;48;5;231m"
	qrReset = "\x1b[0m"
)

// qrText is s as a QR code for a terminal, each line indented by indent:
// two rows of modules to a line in half blocks, dark modules the
// foreground, the four-module quiet zone included.
func qrText(s, indent string) (string, error) {
	c, err := qr.Encode(s, qr.L)
	if err != nil {
		return "", err
	}
	dark := func(x, y int) bool { return c.Black(x-qrQuiet, y-qrQuiet) }
	side := c.Size + 2*qrQuiet
	var b strings.Builder
	for y := 0; y < side; y += 2 {
		b.WriteString(indent)
		b.WriteString(qrInk)
		for x := range side {
			top, bottom := dark(x, y), y+1 < side && dark(x, y+1)
			switch {
			case top && bottom:
				b.WriteRune('█')
			case top:
				b.WriteRune('▀')
			case bottom:
				b.WriteRune('▄')
			default:
				b.WriteRune(' ')
			}
		}
		b.WriteString(qrReset)
		b.WriteByte('\n')
	}
	return b.String(), nil
}
