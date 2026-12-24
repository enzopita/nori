package app

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// sizeUnits are how a person writes a size, as in Docker: each one is 1024 of the one
// before.
const sizeUnits = "bkmgt"

var errSize = errors.New("it is not a size, such as 512m or 2g, where the units are b, k, m, g and t")

// ParseSize reads a size, such as 512m or 1.5GiB, and returns its bytes.
func ParseSize(text string) (int64, error) {
	number, unit := strings.ToLower(text), 0
	if digits := strings.TrimRight(number, "abcdefghijklmnopqrstuvwxyz"); digits != number {
		suffix := number[len(digits):]
		unit = strings.IndexByte(sizeUnits, suffix[0])
		if rest := suffix[1:]; unit < 0 || rest != "" && (unit == 0 || rest != "b" && rest != "ib") {
			return 0, errSize
		}
		number = digits
	}
	size, err := strconv.ParseFloat(number, 64)
	if err != nil {
		return 0, errSize
	}
	size *= math.Pow(1024, float64(unit))
	if size < 1 || size >= math.MaxInt64 || size != math.Trunc(size) {
		return 0, errSize
	}
	return int64(size), nil
}

// FormatSize writes a size as ParseSize reads it.
func FormatSize(size int64) string {
	unit := 0
	for size%1024 == 0 && unit < len(sizeUnits)-1 {
		size /= 1024
		unit++
	}
	return strconv.FormatInt(size, 10) + strings.TrimPrefix(sizeUnits[unit:unit+1], "b")
}
