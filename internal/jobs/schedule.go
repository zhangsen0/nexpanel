package jobs

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zhangsen0/nexpanel/internal/errs"
)

// Schedule is a parsed recurring job schedule. It supports 5-field cron
// expressions (minute hour day-of-month month day-of-week with "*", ranges,
// lists and steps), the macros @hourly/@daily/@weekly/@monthly/@yearly/
// @annually and fixed intervals written as "@every <duration>".
//
// Cron times use the location of the time passed to Next. The core scheduler
// always passes UTC timestamps, so cron expressions are evaluated in UTC.
type Schedule struct {
	expr string
	kind scheduleKind

	interval time.Duration

	minute uint64
	hour   uint64
	dom    uint64
	month  uint64
	dow    uint64

	domAll bool
	dowAll bool
}

type scheduleKind uint8

const (
	scheduleCron scheduleKind = iota + 1
	scheduleEvery
)

// ParseSchedule parses and validates a schedule expression. Invalid
// expressions return an INVALID_ARGUMENT *errs.Error.
func ParseSchedule(expr string) (*Schedule, error) {
	s, err := parseSchedule(expr)
	if err != nil {
		return nil, errs.Invalid("schedule 无效: %v", err)
	}
	return s, nil
}

func parseSchedule(expr string) (*Schedule, error) {
	raw := strings.TrimSpace(expr)
	if raw == "" {
		return nil, fmt.Errorf("表达式为空")
	}
	if raw[0] == '@' {
		fields := strings.Fields(raw)
		if len(fields) == 0 {
			return nil, fmt.Errorf("表达式为空")
		}
		macro := strings.ToLower(fields[0])
		switch macro {
		case "@every":
			if len(fields) != 2 {
				return nil, fmt.Errorf("@every 需要且仅需要一个时长参数")
			}
			d, err := time.ParseDuration(fields[1])
			if err != nil {
				return nil, fmt.Errorf("@every 时长无效: %v", err)
			}
			if d <= 0 {
				return nil, fmt.Errorf("@every 时长必须大于 0")
			}
			return &Schedule{expr: raw, kind: scheduleEvery, interval: d}, nil
		case "@hourly":
			if len(fields) != 1 {
				return nil, fmt.Errorf("宏 %s 不接受额外参数", fields[0])
			}
			return parseCronExpr(raw, "0 * * * *")
		case "@daily":
			if len(fields) != 1 {
				return nil, fmt.Errorf("宏 %s 不接受额外参数", fields[0])
			}
			return parseCronExpr(raw, "0 0 * * *")
		case "@weekly":
			if len(fields) != 1 {
				return nil, fmt.Errorf("宏 %s 不接受额外参数", fields[0])
			}
			return parseCronExpr(raw, "0 0 * * 0")
		case "@monthly":
			if len(fields) != 1 {
				return nil, fmt.Errorf("宏 %s 不接受额外参数", fields[0])
			}
			return parseCronExpr(raw, "0 0 1 * *")
		case "@yearly", "@annually":
			if len(fields) != 1 {
				return nil, fmt.Errorf("宏 %s 不接受额外参数", fields[0])
			}
			return parseCronExpr(raw, "0 0 1 1 *")
		default:
			return nil, fmt.Errorf("不支持的宏 %q", fields[0])
		}
	}
	return parseCronExpr(raw, raw)
}

func parseCronExpr(expr, cron string) (*Schedule, error) {
	fields := strings.Fields(cron)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron 需要 5 个字段，得到 %d 个", len(fields))
	}
	minute, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return nil, fmt.Errorf("minute: %v", err)
	}
	hour, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return nil, fmt.Errorf("hour: %v", err)
	}
	dom, err := parseCronField(fields[2], 1, 31)
	if err != nil {
		return nil, fmt.Errorf("day-of-month: %v", err)
	}
	month, err := parseCronField(fields[3], 1, 12)
	if err != nil {
		return nil, fmt.Errorf("month: %v", err)
	}
	dow, err := parseCronField(fields[4], 0, 7)
	if err != nil {
		return nil, fmt.Errorf("day-of-week: %v", err)
	}
	// Both 0 and 7 mean Sunday.
	if dow&(1<<7) != 0 {
		dow = (dow &^ (1 << 7)) | 1
	}
	s := &Schedule{
		expr:   expr,
		kind:   scheduleCron,
		minute: minute,
		hour:   hour,
		dom:    dom,
		month:  month,
		dow:    dow,
	}
	s.domAll = dom == fullMask(1, 31)
	s.dowAll = dow == fullMask(0, 6)
	// Reject expressions that can never fire (for example February 31st).
	ref := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if s.nextAfter(ref).IsZero() {
		return nil, fmt.Errorf("表达式永远不会触发")
	}
	return s, nil
}

func parseCronField(field string, min, max int) (uint64, error) {
	if field == "" {
		return 0, fmt.Errorf("字段为空")
	}
	var bits uint64
	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return 0, fmt.Errorf("列表项为空")
		}
		base := part
		step := 1
		if idx := strings.Index(part, "/"); idx >= 0 {
			if strings.Count(part, "/") > 1 {
				return 0, fmt.Errorf("步长语法无效 %q", part)
			}
			base = part[:idx]
			stepStr := part[idx+1:]
			if base == "" || stepStr == "" {
				return 0, fmt.Errorf("步长语法无效 %q", part)
			}
			n, err := parseFieldNumber(stepStr)
			if err != nil || n <= 0 {
				return 0, fmt.Errorf("步长无效 %q", stepStr)
			}
			step = n
		}
		start, end := min, max
		if base != "*" {
			if strings.Contains(base, "-") {
				bounds := strings.Split(base, "-")
				if len(bounds) != 2 || bounds[0] == "" || bounds[1] == "" {
					return 0, fmt.Errorf("范围语法无效 %q", base)
				}
				a, err := parseFieldValue(bounds[0], min, max)
				if err != nil {
					return 0, err
				}
				b, err := parseFieldValue(bounds[1], min, max)
				if err != nil {
					return 0, err
				}
				if a > b {
					return 0, fmt.Errorf("范围起点大于终点 %q", base)
				}
				start, end = a, b
			} else {
				v, err := parseFieldValue(base, min, max)
				if err != nil {
					return 0, err
				}
				start = v
				if step == 1 && !strings.Contains(part, "/") {
					end = v
				}
			}
		}
		for v := start; v <= end; v += step {
			bits |= 1 << uint(v)
		}
	}
	if bits == 0 {
		return 0, fmt.Errorf("字段不匹配任何值")
	}
	return bits, nil
}

func parseFieldNumber(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("数值为空")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("非法数值 %q", s)
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("非法数值 %q", s)
	}
	return n, nil
}

func parseFieldValue(s string, min, max int) (int, error) {
	n, err := parseFieldNumber(s)
	if err != nil {
		return 0, err
	}
	if n < min || n > max {
		return 0, fmt.Errorf("数值 %d 超出范围 %d-%d", n, min, max)
	}
	return n, nil
}

func fullMask(min, max int) uint64 {
	var m uint64
	for v := min; v <= max; v++ {
		m |= 1 << uint(v)
	}
	return m
}

func hasBit(bits uint64, v int) bool {
	if v < 0 || v > 63 {
		return false
	}
	return bits&(1<<uint(v)) != 0
}

// Next returns the first occurrence strictly after t. For "@every" it returns
// t plus the interval. For cron expressions it returns the next matching minute
// boundary. It returns the zero time when no future occurrence exists (the
// parser rejects such expressions, so valid schedules always return a time).
func (s *Schedule) Next(t time.Time) time.Time {
	if s == nil {
		return time.Time{}
	}
	switch s.kind {
	case scheduleEvery:
		return t.Add(s.interval)
	case scheduleCron:
		return s.nextAfter(t)
	default:
		return time.Time{}
	}
}

func (s *Schedule) nextAfter(after time.Time) time.Time {
	loc := after.Location()
	if loc == nil {
		loc = time.UTC
	}
	// Cron resolution is one minute; the next matching minute must be strictly
	// after the reference time.
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(10, 0, 0)
	for t.Before(limit) {
		if !hasBit(s.month, int(t.Month())) {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !s.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if !hasBit(s.hour, t.Hour()) {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			continue
		}
		if !hasBit(s.minute, t.Minute()) {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

func (s *Schedule) dayMatches(t time.Time) bool {
	dom := hasBit(s.dom, t.Day())
	dow := hasBit(s.dow, int(t.Weekday()))
	if s.domAll || s.dowAll {
		return dom && dow
	}
	// Standard cron: when both day fields are restricted, either may match.
	return dom || dow
}
