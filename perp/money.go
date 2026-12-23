package perp

import (
	"fmt"
	"strconv"
	"strings"
)

// money is a signed integer number of millionths of USDC. Inputs are decimal
// strings. Never round an exchange amount to cents or parse it as a float.
// At most 1,024 legs of 10^15 micros per side leave room in int64 for
// differences, both endpoint states, and separate cash-flow adjustments.
type money int64

const scale = 1_000_000

func parseAmount(text string) (money, error) {
	s, negative := strings.CutPrefix(text, "-")
	whole, fraction, point := strings.Cut(s, ".")
	if len(whole) == 0 || len(whole) > 10 || len(whole) > 1 && whole[0] == '0' ||
		point && fraction == "" || len(fraction) > 6 {
		return 0, ErrFormat
	}
	digits := whole + fraction + strings.Repeat("0", 6-len(fraction))
	for _, d := range digits {
		if d < '0' || d > '9' {
			return 0, ErrFormat
		}
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n > 1_000_000_000*scale || negative && n == 0 {
		return 0, ErrFormat
	}
	if negative {
		n = -n
	}
	return money(n), nil
}

// String is canonical across equivalent decimal inputs, including negatives
// between zero and one. All arithmetic has the bounded range documented above.
func (m money) String() string {
	if m < 0 {
		return "-" + (-m).String()
	}
	if m%scale == 0 {
		return strconv.FormatInt(int64(m/scale), 10)
	}
	return strings.TrimRight(fmt.Sprintf("%d.%06d", int64(m/scale), int64(m%scale)), "0")
}
