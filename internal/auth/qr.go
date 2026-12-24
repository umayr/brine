package auth

import (
	"errors"
	"fmt"
	"strings"
)

// A QR code of one fixed shape, which is all that adding one-time codes needs:
// version 6 (41 modules a side), error correction M, bytes, mask 0.
const (
	qrSide      = 41
	qrBlocks    = 4
	qrBlockData = 27
	qrBlockECC  = 16
	qrMaxText   = qrBlocks*qrBlockData - 2 // less the mode and the length

	// qrFormat is error correction M with mask 0, as the standard codes it.
	qrFormat = 0x5412
)

// qrModules lays text out. The first index is the row; true is dark.
func qrModules(text string) (dark [qrSide][qrSide]bool, err error) {
	if len(text) > qrMaxText {
		return dark, errors.New("too long for the QR code")
	}
	// Mode "bytes" (4 bits), the length (8), the text, an end mark (4), then
	// padding.
	data := make([]byte, 0, qrBlocks*qrBlockData)
	carry := byte(4)
	for _, b := range append([]byte{byte(len(text))}, text...) {
		data = append(data, carry<<4|b>>4)
		carry = b & 15
	}
	data = append(data, carry<<4)
	for pad := byte(0xEC); len(data) < cap(data); pad ^= 0xEC ^ 0x11 {
		data = append(data, pad)
	}
	// The blocks' bytes are interleaved: all data, then all error correction.
	var words []byte
	for i := range qrBlockData {
		for b := range qrBlocks {
			words = append(words, data[b*qrBlockData+i])
		}
	}
	for i := range qrBlockECC {
		for b := range qrBlocks {
			words = append(words, qrRemainder(data[b*qrBlockData : (b+1)*qrBlockData])[i])
		}
	}

	var fixed [qrSide][qrSide]bool
	set := func(row, col int, on bool) { dark[row][col], fixed[row][col] = on, true }
	for i := range qrSide {
		set(6, i, i%2 == 0)
		set(i, 6, i%2 == 0)
	}
	// square draws rings around a centre; the ring at distance light is light.
	square := func(row, col, reach int, light ...int) {
		for r := max(0, row-reach); r <= min(qrSide-1, row+reach); r++ {
			for c := max(0, col-reach); c <= min(qrSide-1, col+reach); c++ {
				ring, on := max(r-row, row-r, c-col, col-c), true
				for _, l := range light {
					on = on && ring != l
				}
				set(r, c, on)
			}
		}
	}
	square(3, 3, 4, 2, 4)
	square(3, qrSide-4, 4, 2, 4)
	square(qrSide-4, 3, 4, 2, 4)
	square(qrSide-7, qrSide-7, 2, 1)
	for i := range 15 {
		on := qrFormat>>i&1 == 1
		switch {
		case i < 6:
			set(i, 8, on)
		case i < 8:
			set(i+1, 8, on)
		case i == 8:
			set(8, 7, on)
		default:
			set(8, 14-i, on)
		}
		if i < 8 {
			set(8, qrSide-1-i, on)
		} else {
			set(qrSide-15+i, 8, on)
		}
	}
	set(qrSide-8, 8, true)

	// The rest is filled in pairs of columns from the right, up and down in turn.
	bit := 0
	for right := qrSide - 1; right > 0; right -= 2 {
		if right == 6 {
			right--
		}
		for i := range qrSide {
			row := i
			if (right+1)&2 == 0 {
				row = qrSide - 1 - i
			}
			for _, col := range []int{right, right - 1} {
				if fixed[row][col] {
					continue
				}
				on := bit < len(words)*8 && words[bit/8]>>(7-bit%8)&1 == 1
				dark[row][col] = on != ((row+col)%2 == 0)
				bit++
			}
		}
	}
	return dark, nil
}

// qrTimes multiplies in the field QR codes use, GF(256) modulo 0x11D.
func qrTimes(x, y byte) byte {
	z := 0
	for i := 7; i >= 0; i-- {
		z = z<<1 ^ z>>7*0x11D ^ int(y>>i&1)*int(x)
	}
	return byte(z)
}

// qrRemainder is the Reed-Solomon error correction of one block.
func qrRemainder(data []byte) [qrBlockECC]byte {
	divisor := [qrBlockECC]byte{qrBlockECC - 1: 1}
	root := byte(1)
	for range qrBlockECC {
		for j := range divisor {
			divisor[j] = qrTimes(divisor[j], root)
			if j+1 < len(divisor) {
				divisor[j] ^= divisor[j+1]
			}
		}
		root = qrTimes(root, 2)
	}
	var out [qrBlockECC]byte
	for _, b := range data {
		factor := b ^ out[0]
		copy(out[:], out[1:])
		out[qrBlockECC-1] = 0
		for i := range out {
			out[i] ^= qrTimes(divisor[i], factor)
		}
	}
	return out
}

// qrSVG draws text as a QR code with the light border it needs. It is black on
// white in either theme, so that any camera reads it.
func qrSVG(text string) (string, error) {
	dark, err := qrModules(text)
	if err != nil {
		return "", err
	}
	var path strings.Builder
	for row := range dark {
		for col, on := range dark[row] {
			if on {
				fmt.Fprintf(&path, "M%d %dh1v1h-1z", col+4, row+4)
			}
		}
	}
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %[1]d %[1]d" shape-rendering="crispEdges"><path fill="#fff" d="M0 0h%[1]dv%[1]dH0z"/><path d="%[2]s"/></svg>`, qrSide+8, path.String()), nil
}
