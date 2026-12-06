package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var (
	// ErrInvalidDZPhone is returned when a phone number does not match Algerian mobile format ^0[567][0-9]{8}$.
	ErrInvalidDZPhone = errors.New("invalid algerian phone number")

	// ErrTrivialDZPhone is returned when a phone number is a trivial/repetitive/sequential fake number.
	ErrTrivialDZPhone = errors.New("trivial or repetitive phone sequence")

	dzMobileRegex = regexp.MustCompile(`^0[567][0-9]{8}$`)
)

// NormalizeAndValidateDZPhone normalizes an Algerian mobile phone number
// (handling +213, 00213, 213, whitespace, punctuation, and Arabic-Indic digits),
// validates it against ^0[567][0-9]{8}$, and rejects trivial repetitive or sequential patterns.
func NormalizeAndValidateDZPhone(raw string) (string, error) {
	cleaned := cleanPhoneInput(raw)
	if cleaned == "" {
		return "", fmt.Errorf("%w: empty phone", ErrInvalidDZPhone)
	}

	switch {
	case strings.HasPrefix(cleaned, "+213"):
		cleaned = "0" + cleaned[4:]
	case strings.HasPrefix(cleaned, "00213"):
		cleaned = "0" + cleaned[5:]
	case len(cleaned) == 12 && strings.HasPrefix(cleaned, "213"):
		cleaned = "0" + cleaned[3:]
	case len(cleaned) == 9 && (cleaned[0] == '5' || cleaned[0] == '6' || cleaned[0] == '7'):
		cleaned = "0" + cleaned
	}

	if !dzMobileRegex.MatchString(cleaned) {
		return "", fmt.Errorf("%w: must match ^0[567][0-9]{8}$", ErrInvalidDZPhone)
	}

	if isTrivialDZPhone(cleaned) {
		return "", fmt.Errorf("%w: %s", ErrTrivialDZPhone, cleaned)
	}

	return cleaned, nil
}

// cleanPhoneInput translates Arabic-Indic digits to ASCII and strips formatting characters.
func cleanPhoneInput(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range strings.TrimSpace(raw) {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= '٠' && r <= '٩': // Arabic-Indic digits U+0660..U+0669
			b.WriteRune('0' + (r - '٠'))
		case r >= '۰' && r <= '۹': // Extended Arabic-Indic digits U+06F0..U+06F9
			b.WriteRune('0' + (r - '۰'))
		case r == '+' && b.Len() == 0:
			b.WriteRune('+')
		case r == ' ' || r == '-' || r == '.' || r == '(' || r == ')' || r == '/' || r == '\t':
			// strip formatting separators
		default:
			// keep unexpected characters so regex validation rejects them
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isTrivialDZPhone rejects obvious fake/test sequences in the 8 subscriber digits (after 05/06/07).
func isTrivialDZPhone(normalized string) bool {
	if len(normalized) != 10 {
		return true
	}
	sub := normalized[2:] // 8 subscriber digits

	// 1. All identical or 7+ identical digits in the 8 subscriber digits (e.g. 0555555555, 0600000000, 0711111112).
	var freq [10]int
	for i := 0; i < len(sub); i++ {
		d := sub[i] - '0'
		freq[d]++
		if freq[d] >= 7 {
			return true
		}
	}

	// 2. Repeating 2-digit pattern across all 8 subscriber digits (e.g. 0512121212, 0601010101).
	if sub[0] == sub[2] && sub[0] == sub[4] && sub[0] == sub[6] &&
		sub[1] == sub[3] && sub[1] == sub[5] && sub[1] == sub[7] {
		return true
	}

	// 3. Strictly ascending or descending 8-digit subscriber sequence (e.g. 0512345678, 0698765432).
	isAsc := true
	isDesc := true
	for i := 1; i < len(sub); i++ {
		if int(sub[i])-int(sub[i-1]) != 1 {
			isAsc = false
		}
		if int(sub[i-1])-int(sub[i]) != 1 {
			isDesc = false
		}
	}
	if isAsc || isDesc {
		return true
	}

	// 4. Strictly ascending/descending across all last 9 digits (e.g. 0567890123 -> handled if mod10, plus 0543210987).
	// Check 7+ consecutive ascending or descending digits inside the 8 subscriber digits.
	ascRun, descRun := 1, 1
	for i := 1; i < len(sub); i++ {
		diff := int(sub[i]) - int(sub[i-1])
		if diff == 1 {
			ascRun++
			descRun = 1
		} else if diff == -1 {
			descRun++
			ascRun = 1
		} else {
			ascRun = 1
			descRun = 1
		}
		if ascRun >= 7 || descRun >= 7 {
			return true
		}
	}

	return false
}

// ToE164NoPlus converts a normalized Algerian mobile number (0[567]XXXXXXXX) to E.164 without '+' (213XXXXXXXXX).
func ToE164NoPlus(normalizedDZPhone string) string {
	if len(normalizedDZPhone) == 10 && normalizedDZPhone[0] == '0' {
		return "213" + normalizedDZPhone[1:]
	}
	return normalizedDZPhone
}

// HashPhoneForMetaCAPI returns the lowercase SHA-256 hex digest in Meta CAPI format (E.164 without '+', e.g. 213550123456).
func HashPhoneForMetaCAPI(normalizedDZPhone string) string {
	sum := sha256.Sum256([]byte(ToE164NoPlus(normalizedDZPhone)))
	return hex.EncodeToString(sum[:])
}

// HashPhoneForTikTokEvents returns the lowercase SHA-256 hex digest in TikTok Events API format (E.164 with '+', e.g. +213550123456).
func HashPhoneForTikTokEvents(normalizedDZPhone string) string {
	sum := sha256.Sum256([]byte("+" + ToE164NoPlus(normalizedDZPhone)))
	return hex.EncodeToString(sum[:])
}
