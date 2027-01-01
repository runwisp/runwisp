// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package executor

import (
	"fmt"
	"image/color"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

const (
	sgrBold = iota
	sgrFaint
	sgrItalic
	sgrUnderline
	sgrBlink
	sgrReverse
	sgrConceal
	sgrStrike
	sgrOverline
	sgrForeground
	sgrBackground
	sgrUnderlineColor
	sgrSlots
)

// sgrSets and sgrClears are the slots a code without arguments turns on or off.
var (
	sgrSets = map[int]int{1: sgrBold, 2: sgrFaint, 3: sgrItalic, 4: sgrUnderline, 5: sgrBlink, 6: sgrBlink,
		7: sgrReverse, 8: sgrConceal, 9: sgrStrike, 21: sgrUnderline, 53: sgrOverline}
	sgrClears = map[int][]int{22: {sgrBold, sgrFaint}, 23: {sgrItalic}, 24: {sgrUnderline}, 25: {sgrBlink},
		27: {sgrReverse}, 28: {sgrConceal}, 29: {sgrStrike}, 39: {sgrForeground}, 49: {sgrBackground},
		55: {sgrOverline}, 59: {sgrUnderlineColor}}
	sgrColors = map[int]int{38: sgrForeground, 48: sgrBackground, 58: sgrUnderlineColor}
)

// sgrPen is the style in effect: the code that set each slot, or "". Keeping the
// state instead of the codes that led to it bounds its size, and a colour closed
// with 39 leaves no trace.
type sgrPen [sgrSlots]string

// apply changes the pen as one CSI … m does. Unknown codes are ignored.
func (p *sgrPen) apply(params ansi.Params) {
	if len(params) == 0 {
		*p = sgrPen{}
	}
	for i := 0; i < len(params); i++ {
		code := params[i].Param(0)
		if slot, ok := sgrColors[code]; ok {
			value, n := readSGRColor(code, params[i:])
			if n == 0 {
				return // what follows may be the colour's arguments, not codes
			}
			p[slot] = value
			i += n - 1
			continue
		}
		p.applyCode(code)
		// Sub-parameters, such as the curly underline 4:3, are not codes. 4:0 is off.
		for params[i].HasMore() && i+1 < len(params) {
			i++
			if code == 4 && params[i].Param(0) == 0 {
				p[sgrUnderline] = ""
			}
		}
	}
}

func (p *sgrPen) applyCode(code int) {
	switch {
	case code == 0:
		*p = sgrPen{}
	case code >= 30 && code <= 37, code >= 90 && code <= 97:
		p[sgrForeground] = strconv.Itoa(code)
	case code >= 40 && code <= 47, code >= 100 && code <= 107:
		p[sgrBackground] = strconv.Itoa(code)
	default:
		if slot, ok := sgrSets[code]; ok {
			p[slot] = strconv.Itoa(code)
		}
		for _, slot := range sgrClears[code] {
			p[slot] = ""
		}
	}
}

// readSGRColor reads a 256-colour or RGB value in any notation and returns it in
// the common one with semicolons, with the number of params read, 0 if malformed.
func readSGRColor(code int, params ansi.Params) (string, int) {
	var c color.Color
	n := ansi.ReadStyleColor(params, &c)
	switch c := c.(type) {
	case nil:
		return "", n
	case ansi.IndexedColor:
		return fmt.Sprintf("%d;5;%d", code, uint8(c)), n
	default:
		r, g, b, _ := c.RGBA()
		return fmt.Sprintf("%d;2;%d;%d;%d", code, r>>8, g>>8, b>>8), n
	}
}

// String sets the pen from an unstyled state. 256-colour and RGB codes get their own
// sequence: the web UI's log view misreads them when they share one.
func (p *sgrPen) String() string {
	var plain []string
	var extended string
	for _, code := range p {
		switch {
		case strings.Contains(code, ";"):
			extended += "\x1b[" + code + "m"
		case code != "":
			plain = append(plain, code)
		}
	}
	if len(plain) == 0 {
		return extended
	}
	return "\x1b[" + strings.Join(plain, ";") + "m" + extended
}
