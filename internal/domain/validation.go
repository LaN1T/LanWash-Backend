package domain

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Порт ru.lanwash.demo.domain.Validation.kt. Сообщения об ошибках — в местах вызова, как в Kotlin.

func NormalizePhone(input string) string {
	var b strings.Builder
	for _, r := range input {
		if unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	digits := b.String()
	national := digits
	if utf8.RuneCountInString(digits) == 11 && (digits[0] == '7' || digits[0] == '8') {
		national = digits[1:]
	}
	if utf8.RuneCountInString(national) == 10 {
		return "+7" + national
	}
	return "+" + digits
}

var phonePattern = regexp.MustCompile(`^\+7[0-9]{10}$`)

func IsValidPhone(input string) bool { return phonePattern.MatchString(NormalizePhone(input)) }

func hasRune(s string, f func(rune) bool) bool {
	for _, r := range s {
		if f(r) {
			return true
		}
	}
	return false
}

func PasswordScore(password string) int {
	length := utf8.RuneCountInString(password)
	hasBothCases := hasRune(password, unicode.IsLower) && hasRune(password, unicode.IsUpper)
	hasDigit := hasRune(password, unicode.IsDigit)
	score := 0
	if length >= 8 {
		score = 1
	}
	if hasBothCases {
		score++
	}
	if hasDigit {
		score++
	}
	if hasRune(password, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsSpace(r) }) {
		score++
	}
	if length >= 12 && hasDigit && hasBothCases {
		score++
	}
	low := 1
	if length == 0 {
		low = 0
	}
	return min(max(score, low), 4)
}

func IsValidPassword(password string) bool {
	length := utf8.RuneCountInString(password)
	return length >= 8 && length <= 128 && PasswordScore(password) >= 3 &&
		hasRune(password, unicode.IsLetter) && hasRune(password, unicode.IsDigit) && !hasRune(password, unicode.IsSpace)
}

const PasswordRule = "Используйте от 8 символов, буквы разного регистра и цифры"

var latinToCyrillic = map[rune]rune{'A': 'А', 'B': 'В', 'E': 'Е', 'K': 'К', 'M': 'М', 'H': 'Н',
	'O': 'О', 'P': 'Р', 'C': 'С', 'T': 'Т', 'Y': 'У', 'X': 'Х'}

func NormalizePlate(input string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(input) {
		if unicode.IsSpace(r) {
			continue
		}
		if c, ok := latinToCyrillic[r]; ok {
			r = c
		}
		b.WriteRune(r)
	}
	return b.String()
}

var platePattern = regexp.MustCompile(`^[АВЕКМНОРСТУХ][0-9]{3}[АВЕКМНОРСТУХ]{2}$`)

func IsValidPlate(plate string) bool { return platePattern.MatchString(NormalizePlate(plate)) }

var extraRegions = map[string]bool{}

func init() {
	for _, code := range strings.Fields(`102 103 104 107 109 110 111 113 116 118 121 123 124 125 126
		134 136 138 139 142 147 150 152 154 155 156 158 159 161 163
		164 167 169 172 173 174 176 177 178 180 181 182 184 185 186
		188 190 192 193 194 195 196 197 198 199 702 716 725 750 761
		763 774 777 784 790 797 799`) {
		extraRegions[code] = true
	}
}

func IsValidRegion(region string) bool {
	if len(region) == 2 && region[0] >= '0' && region[0] <= '9' && region[1] >= '0' && region[1] <= '9' {
		return region != "00"
	}
	return extraRegions[region]
}

var hoursPattern = regexp.MustCompile(`^([0-2][0-9]):([0-5][0-9])–([0-2][0-9]):([0-5][0-9])$`)

func IsValidWashHours(input string) bool {
	if input == "Круглосуточно" {
		return true
	}
	m := hoursPattern.FindStringSubmatch(input)
	if m == nil {
		return false
	}
	n := func(s string) int { v, _ := strconv.Atoi(s); return v }
	fromH, fromM, toH, toM := n(m[1]), n(m[2]), n(m[3]), n(m[4])
	return fromH < 24 && toH < 24 && fromH*60+fromM < toH*60+toM
}

// Len — длина строки в символах (как String.length в Kotlin для кириллицы и латиницы).
func Len(s string) int { return utf8.RuneCountInString(s) }

// Trim повторяет Kotlin String.trim().
func Trim(s string) string { return strings.TrimFunc(s, unicode.IsSpace) }

func HasControl(s string) bool { return hasRune(s, unicode.IsControl) }
