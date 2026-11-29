package domain

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const MaxCreditMilli int64 = 1_000_000_000_000
const MinPublishedMultiplierMilli int64 = 10

var creditPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})(\.[0-9]{1,3})?$`)
var multiplierPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})(\.[0-9]{1,2})?$`)

func ParseCredits(value string) (int64, error) {
	value = strings.TrimSpace(value)
	if !creditPattern.MatchString(value) {
		return 0, NewError(CodeValidation, "credits must be a decimal value with at most three fractional digits")
	}
	parts := strings.SplitN(value, ".", 2)
	whole, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, NewError(CodeValidation, "credits are out of range")
	}
	fraction := ""
	if len(parts) == 2 {
		fraction = parts[1]
	}
	fraction += strings.Repeat("0", 3-len(fraction))
	fractionValue, _ := strconv.ParseInt(fraction, 10, 64)
	if whole > MaxCreditMilli/1000 {
		return 0, NewError(CodeValidation, "credits are out of range")
	}
	milli := whole*1000 + fractionValue
	if milli > MaxCreditMilli {
		return 0, NewError(CodeValidation, "credits are out of range")
	}
	return milli, nil
}

func FormatCredits(milli int64) string {
	if milli < 0 {
		return "-" + FormatCredits(-milli)
	}
	return fmt.Sprintf("%d.%03d", milli/1000, milli%1000)
}

func ParseMultiplier(value string) (int64, error) {
	value = strings.TrimSpace(value)
	if !multiplierPattern.MatchString(value) {
		return 0, NewError(CodeValidation, "计费倍率须为 0 至 1000000000 的十进制数值，最多两位小数")
	}
	parts := strings.SplitN(value, ".", 2)
	whole, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, NewError(CodeValidation, "计费倍率超过上限 1000000000")
	}
	fraction := ""
	if len(parts) == 2 {
		fraction = parts[1]
	}
	fraction += strings.Repeat("0", 2-len(fraction))
	fractionValue, _ := strconv.ParseInt(fraction, 10, 64)
	milli := whole*1000 + fractionValue*10
	if milli > MaxCreditMilli {
		return 0, NewError(CodeValidation, "计费倍率超过上限 1000000000")
	}
	return milli, nil
}

func FormatMultiplier(milli int64) string {
	if milli < 0 {
		return "-" + FormatMultiplier(-milli)
	}
	if milli%10 != 0 {
		return FormatCredits(milli)
	}
	return fmt.Sprintf("%d.%02d", milli/1000, (milli%1000)/10)
}

// ValidateConfiguredMultiplier applies the same precision rules to new input
// and to a value already stored by an older release.
func ValidateConfiguredMultiplier(milli int64) error {
	if milli < MinPublishedMultiplierMilli {
		return NewError(CodeValidation, fmt.Sprintf("倍率 %s 低于 0.01，请先修正", FormatMultiplier(milli)))
	}
	if milli > MaxCreditMilli {
		return NewError(CodeValidation, fmt.Sprintf("倍率 %s 超过上限 1000000000，请先修正", FormatMultiplier(milli)))
	}
	if milli%10 != 0 {
		return NewError(CodeValidation, fmt.Sprintf("倍率 %s 超过两位小数，请先修正", FormatMultiplier(milli)))
	}
	return nil
}

// ValidatePublishedMultiplier is used at every publication boundary.
func ValidatePublishedMultiplier(milli *int64) error {
	if milli == nil {
		return NewError(CodeModelNotReady, "尚未设置计费倍率，请先填写至少 0.01")
	}
	if err := ValidateConfiguredMultiplier(*milli); err != nil {
		return NewError(CodeModelNotReady, "无法启用模型："+err.Error())
	}
	return nil
}
