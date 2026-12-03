package envprovider

import (
	"fmt"
	"strconv"
	"strings"
)

// ValidateAllowedGroupRange 校验形如 "1-10" 或 "1-5,11-15" 的组号范围。
func ValidateAllowedGroupRange(spec string) error {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil
	}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		bounds := strings.Split(part, "-")
		if len(bounds) > 2 {
			return fmt.Errorf("组号范围片段不合法: %s", part)
		}
		start, err := strconv.Atoi(strings.TrimSpace(bounds[0]))
		if err != nil || start < 1 {
			return fmt.Errorf("组号范围片段不合法: %s", part)
		}
		end := start
		if len(bounds) == 2 {
			end, err = strconv.Atoi(strings.TrimSpace(bounds[1]))
			if err != nil || end < start {
				return fmt.Errorf("组号范围片段不合法: %s", part)
			}
		}
		if end > 250 {
			return fmt.Errorf("组号范围不能超过 250: %s", part)
		}
	}
	return nil
}

// GroupAllowedByRange 判断组号是否落在可空调度范围内（空范围表示全部允许）。
func GroupAllowedByRange(spec *string, groupNo int) bool {
	if spec == nil || strings.TrimSpace(*spec) == "" {
		return true
	}
	for _, part := range strings.Split(*spec, ",") {
		bounds := strings.Split(strings.TrimSpace(part), "-")
		start, err := strconv.Atoi(strings.TrimSpace(bounds[0]))
		if err != nil {
			continue
		}
		end := start
		if len(bounds) == 2 {
			end, err = strconv.Atoi(strings.TrimSpace(bounds[1]))
			if err != nil {
				continue
			}
		}
		if groupNo >= start && groupNo <= end {
			return true
		}
	}
	return false
}
