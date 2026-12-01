package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"risk-engine/internal/database"
	"risk-engine/internal/models"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

// CheckRequest is the input for risk checking.
type CheckRequest struct {
	IP          string `json:"ip"`
	UserAgent   string `json:"user_agent"`
	CookieID    string `json:"cookie_id"`
	Campaign    string `json:"campaign"`
	RequestID   string `json:"-"`
}

// CheckResult matches the API contract in the development doc.
type CheckResult struct {
	IP                 string `json:"ip"`
	Country            string `json:"country"`
	CountryIP2Location string `json:"country_ip2location"`
	CountryMaxMind     string `json:"country_maxmind"`
	CityMaxMind        string `json:"city_maxmind"`
	ASNMaxMind         string `json:"asn_maxmind"`
	City               string `json:"city"`
	ISP                string `json:"isp"`
	ASN                string `json:"asn"`
	IsProxy            bool   `json:"is_proxy"`
	ProxyType          string `json:"proxy_type,omitempty"`
	ProxySource        string `json:"proxy_source,omitempty"`
	IsVPN              bool   `json:"is_vpn"`
	IsDatacenter       bool   `json:"is_datacenter"`
	RiskScore          int    `json:"risk_score"`
	Action             string `json:"action"`
	RuleHit            string `json:"rule_hit,omitempty"`
	RequestID          string `json:"request_id,omitempty"`
}

type cachedRisk struct {
	Info      *database.IPInfo `json:"info"`
	Score     int              `json:"score"`
	Action    string           `json:"action"`
	RuleHit   string           `json:"rule_hit"`
	ExpiredAt time.Time        `json:"expired_at"`
}

type RiskService struct {
	db    *gorm.DB
	redis *redis.Client
	ipdb  *database.IPDB
}

func NewRiskService(db *gorm.DB, rdb *redis.Client, ipdb *database.IPDB) *RiskService {
	return &RiskService{db: db, redis: rdb, ipdb: ipdb}
}

func (s *RiskService) DB() *gorm.DB {
	return s.db
}

// FilterResult is the boolean result used by the PHP landing page.
type FilterResult struct {
	Result             bool   `json:"result"`
	Country            string `json:"-"`
	CountryIP2Location string `json:"-"`
	CountryMaxMind     string `json:"-"`
	RiskScore          int    `json:"-"`
	Action             string `json:"-"`
	RuleHit            string `json:"-"`
}

// Filter evaluates an IP for the PHP front-end.
// Logic: if no country from IP DB -> allow (true).
//        if targetCountry == "ALL" -> allow as long as not proxy.
//        if targetCountry list contains the IP country and not proxy -> allow.
//        otherwise -> block.
func (s *RiskService) Filter(ctx context.Context, ip, targetCountries string) (*FilterResult, error) {
	if ip == "" {
		return nil, fmt.Errorf("ip is required")
	}

	info, err := s.ipdb.Query(ip)
	if err != nil {
		return nil, fmt.Errorf("ip query failed: %w", err)
	}

	countryIP2L := info.Country
	if countryIP2L == "" {
		countryIP2L = info.CountryLong
	}
	countryMaxMind := info.CountryMaxMind

	// Primary decision country used for reporting; prefer IP2Location.
	country := countryIP2L
	if country == "" {
		country = countryMaxMind
	}

	// Build a readable proxy hit summary, e.g. "proxy:yes(PUB)" or "proxy:no".
	proxyHit := "proxy:no"
	if info.IsProxy || info.IsVPN || info.IsTor || info.IsDatacenter {
		var details []string
		if info.IsVPN {
			details = append(details, "VPN")
		}
		if info.IsTor {
			details = append(details, "TOR")
		}
		if info.IsDatacenter {
			details = append(details, "DCH")
		}
		if info.ProxyType != "" && !strings.EqualFold(info.ProxyType, "VPN") && !strings.EqualFold(info.ProxyType, "TOR") && !strings.EqualFold(info.ProxyType, "DCH") {
			details = append(details, strings.ToUpper(info.ProxyType))
		}
		if len(details) == 0 {
			details = append(details, "YES")
		}
		proxyHit = "proxy:yes(" + strings.Join(details, "/") + ")"
	}
	if info.ProxySource != "" {
		proxyHit += "[" + info.ProxySource + "]"
	}

	// If proxy/VPN/Tor/datacenter -> block.
	if info.IsProxy || info.IsVPN || info.IsTor || info.IsDatacenter {
		score, action, _ := s.calculateScore(ctx, info)
		return &FilterResult{
			Result:             false,
			Country:            country,
			CountryIP2Location: countryIP2L,
			CountryMaxMind:     countryMaxMind,
			RiskScore:          score,
			Action:             action,
			RuleHit:            proxyHit,
		}, nil
	}

	// If we cannot determine the country from either source, default allow.
	if countryIP2L == "" && countryMaxMind == "" {
		return &FilterResult{
			Result:             true,
			Action:             "allow",
			CountryIP2Location: countryIP2L,
			CountryMaxMind:     countryMaxMind,
			RuleHit:            "unknown_country & " + proxyHit,
		}, nil
	}

	// Empty targetCountries or ALL means any country is allowed.
	trimmedTargets := strings.TrimSpace(targetCountries)
	if trimmedTargets == "" || strings.EqualFold(trimmedTargets, "ALL") {
		return &FilterResult{
			Result:             true,
			Country:            country,
			CountryIP2Location: countryIP2L,
			CountryMaxMind:     countryMaxMind,
			Action:             "allow",
			RuleHit:            "all_countries_allowed & " + proxyHit,
		}, nil
	}

	// Check target countries against either source.
	targets := splitAndTrim(targetCountries, ",")
	matchedIP2L := countryMatchesAny(targets, countryIP2L)
	matchedMaxMind := countryMatchesAny(targets, countryMaxMind)
	if matchedIP2L || matchedMaxMind {
		source := "ip2location"
		if matchedMaxMind && !matchedIP2L {
			source = "maxmind"
		} else if matchedMaxMind && matchedIP2L {
			source = "ip2location+maxmind"
		}
		return &FilterResult{
			Result:             true,
			Country:            country,
			CountryIP2Location: countryIP2L,
			CountryMaxMind:     countryMaxMind,
			Action:             "allow",
			RuleHit:            "country_match:" + strings.ToUpper(country) + "[" + source + "] & " + proxyHit,
		}, nil
	}

	return &FilterResult{
		Result:             false,
		Country:            country,
		CountryIP2Location: countryIP2L,
		CountryMaxMind:     countryMaxMind,
		Action:             "block",
		RuleHit:            "country_mismatch:ip2location=" + strings.ToUpper(countryIP2L) + ",maxmind=" + strings.ToUpper(countryMaxMind) + "!=" + strings.ToUpper(trimmedTargets) + " & " + proxyHit,
	}, nil
}

func countryMatchesAny(targets []string, countries ...string) bool {
	for _, c := range countries {
		c = strings.TrimSpace(strings.ToUpper(c))
		if c == "" {
			continue
		}
		for _, t := range targets {
			if strings.EqualFold(t, c) {
				return true
			}
		}
	}
	return false
}

func splitAndTrim(s, sep string) []string {
	parts := strings.Split(s, sep)
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (s *RiskService) Check(ctx context.Context, req CheckRequest) (*CheckResult, error) {
	if req.IP == "" {
		return nil, fmt.Errorf("ip is required")
	}

	// 1. Try cache.
	cacheKey := "risk:ip:" + req.IP
	if cached, err := s.getCache(ctx, cacheKey); err == nil && cached != nil {
		return s.buildResult(req, cached.Info, cached.Score, cached.Action, cached.RuleHit), nil
	}

	// 2. Query IP databases.
	info, err := s.ipdb.Query(req.IP)
	if err != nil {
		return nil, fmt.Errorf("ip query failed: %w", err)
	}

	// 3. Score.
	score, action, ruleHit := s.calculateScore(ctx, info)

	// 4. Cache and return.
	return s.cacheAndReturn(ctx, cacheKey, info, score, action, ruleHit), nil
}

func (s *RiskService) buildResult(req CheckRequest, info *database.IPInfo, score int, action, ruleHit string) *CheckResult {
	country := info.Country
	if country == "" {
		country = info.CountryLong
	}
	countryIP2L := info.Country
	if countryIP2L == "" {
		countryIP2L = info.CountryLong
	}
	return &CheckResult{
		IP:                 info.IP,
		Country:            country,
		CountryIP2Location: countryIP2L,
		CountryMaxMind:     info.CountryMaxMind,
		CityMaxMind:        info.CityMaxMind,
		ASNMaxMind:         info.ASNMaxMind,
		City:               info.City,
		ISP:                info.ISP,
		ASN:                info.ASN,
		IsProxy:            info.IsProxy,
		ProxyType:          info.ProxyType,
		ProxySource:        info.ProxySource,
		IsVPN:              info.IsVPN,
		IsDatacenter:       info.IsDatacenter,
		RiskScore:          score,
		Action:             action,
		RuleHit:            ruleHit,
		RequestID:          req.RequestID,
	}
}

func (s *RiskService) cacheAndReturn(ctx context.Context, key string, info *database.IPInfo, score int, action, ruleHit string) *CheckResult {
	_ = s.setCache(ctx, key, info, score, action, ruleHit, 10*time.Minute)
	return s.buildResult(CheckRequest{IP: info.IP, RequestID: ""}, info, score, action, ruleHit)
}

func (s *RiskService) getCache(ctx context.Context, key string) (*cachedRisk, error) {
	data, err := s.redis.Get(ctx, key).Bytes()
	if err != nil {
		return nil, err
	}
	var cr cachedRisk
	if err := json.Unmarshal(data, &cr); err != nil {
		return nil, err
	}
	if time.Now().After(cr.ExpiredAt) {
		return nil, fmt.Errorf("cache expired")
	}
	return &cr, nil
}

func (s *RiskService) setCache(ctx context.Context, key string, info *database.IPInfo, score int, action, ruleHit string, ttl time.Duration) error {
	cr := cachedRisk{
		Info:      info,
		Score:     score,
		Action:    action,
		RuleHit:   ruleHit,
		ExpiredAt: time.Now().Add(ttl),
	}
	data, err := json.Marshal(cr)
	if err != nil {
		return err
	}
	return s.redis.Set(ctx, key, data, ttl).Err()
}

// FilterBatch evaluates many IPs with the same rules as Filter, in input
// order. Errors are fail-open (result=true) per item, matching the
// single-IP endpoint behavior.
func (s *RiskService) FilterBatch(ctx context.Context, ips []string, targetCountries string) []BatchFilterItem {
	items := make([]BatchFilterItem, 0, len(ips))
	for _, ip := range ips {
		item := BatchFilterItem{IP: strings.TrimSpace(ip), Result: true}
		res, err := s.Filter(ctx, item.IP, targetCountries)
		if err != nil {
			items = append(items, item)
			continue
		}
		item.Result = res.Result
		items = append(items, item)
	}
	return items
}

// BatchFilterItem is one entry of a results batch response.
type BatchFilterItem struct {
	IP     string `json:"ip"`
	Result bool   `json:"result"`
}

// BatchCheckItem is one entry of a check batch response. CheckResult is
// flattened into the item when the IP was evaluated successfully; Error is
// set otherwise.
type BatchCheckItem struct {
	IP    string `json:"ip"`
	Valid bool   `json:"valid"`
	Error string `json:"error,omitempty"`
	*CheckResult
}

// CheckBatch evaluates many IPs in one call. Dynamic rules are loaded once
// for the whole batch; each IP still goes through the normal cache + query
// + score path.
func (s *RiskService) CheckBatch(ctx context.Context, ips []string, req CheckRequest) []BatchCheckItem {
	rules, _ := s.loadActiveRules(ctx)

	items := make([]BatchCheckItem, 0, len(ips))
	for _, raw := range ips {
		ip := strings.TrimSpace(raw)
		item := BatchCheckItem{IP: ip}
		if ip == "" || net.ParseIP(ip) == nil {
			item.Error = "invalid ip"
			items = append(items, item)
			continue
		}
		item.Valid = true

		cacheKey := "risk:ip:" + ip
		if cached, err := s.getCache(ctx, cacheKey); err == nil && cached != nil {
			item.CheckResult = s.buildResult(req, cached.Info, cached.Score, cached.Action, cached.RuleHit)
			items = append(items, item)
			continue
		}

		info, err := s.ipdb.Query(ip)
		if err != nil {
			item.Error = "ip query failed"
			items = append(items, item)
			continue
		}

		score, action, ruleHit := s.scoreWithRules(info, rules)
		_ = s.setCache(ctx, cacheKey, info, score, action, ruleHit, 10*time.Minute)
		item.CheckResult = s.buildResult(req, info, score, action, ruleHit)
		items = append(items, item)
	}
	return items
}

func (s *RiskService) calculateScore(ctx context.Context, info *database.IPInfo) (int, string, string) {
	rules, _ := s.loadActiveRules(ctx)
	return s.scoreWithRules(info, rules)
}

func (s *RiskService) scoreWithRules(info *database.IPInfo, rules []models.RiskRule) (int, string, string) {
	score := 0
	var hits []string

	// Built-in rules aligned with the development doc.
	if info.IsVPN {
		score += 30
		hits = append(hits, "vpn")
	}
	if info.IsProxy {
		score += 40
		hits = append(hits, "proxy")
	}
	if info.IsDatacenter {
		score += 30
		hits = append(hits, "datacenter")
	}
	if info.IsTor {
		score += 80
		hits = append(hits, "tor")
	}

	for _, rule := range rules {
		if matchRule(info, rule.Condition) {
			score += rule.Score
			hits = append(hits, rule.Name)
			if rule.Action != "" {
				// Action override from a matching rule is noted but final
				// action is still derived from the total score.
				_ = rule.Action
			}
		}
	}

	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}

	action := scoreToAction(score)
	return score, action, strings.Join(hits, ",")
}

func scoreToAction(score int) string {
	switch {
	case score >= 0 && score < 30:
		return "safe"
	case score >= 30 && score < 70:
		return "review"
	default:
		return "block"
	}
}

func (s *RiskService) loadActiveRules(ctx context.Context) ([]models.RiskRule, error) {
	if s.db == nil {
		// Database is optional (see main.go): without it, scoring falls back
		// to the built-in rules only. This keeps /api/v1/check available when
		// PostgreSQL is down, same as /api/v1/results.
		return nil, nil
	}
	var rules []models.RiskRule
	if err := s.db.WithContext(ctx).Where("status = ?", 1).Find(&rules).Error; err != nil {
		return nil, err
	}
	return rules, nil
}

// matchRule supports a tiny subset of expressions, e.g.:
//   is_vpn == true
//   is_datacenter = 1
//   country == CN
//   proxy_type == VPN
func matchRule(info *database.IPInfo, cond string) bool {
	cond = strings.TrimSpace(cond)
	// Normalize separators.
	cond = strings.ReplaceAll(cond, "==", "=")
	parts := strings.SplitN(cond, "=", 2)
	if len(parts) != 2 {
		return false
	}
	field := strings.TrimSpace(strings.ToLower(parts[0]))
	value := strings.TrimSpace(parts[1])

	var actual string
	switch field {
	case "is_vpn", "vpn":
		actual = strconv.FormatBool(info.IsVPN)
	case "is_proxy", "proxy":
		actual = strconv.FormatBool(info.IsProxy)
	case "is_datacenter", "datacenter", "hosting":
		actual = strconv.FormatBool(info.IsDatacenter)
	case "is_tor", "tor":
		actual = strconv.FormatBool(info.IsTor)
	case "country":
		actual = info.Country
	case "isp":
		actual = info.ISP
	case "asn":
		actual = info.ASN
	case "usage_type":
		actual = info.UsageType
	case "proxy_type":
		actual = info.ProxyType
	default:
		return false
	}

	// Boolean match accepts true/1/yes.
	lowerVal := strings.ToLower(value)
	if lowerVal == "true" || lowerVal == "1" || lowerVal == "yes" {
		return strings.ToLower(actual) == "true" || actual == "1" || strings.ToLower(actual) == "yes"
	}
	if lowerVal == "false" || lowerVal == "0" || lowerVal == "no" {
		return strings.ToLower(actual) == "false" || actual == "0" || strings.ToLower(actual) == "no"
	}

	return strings.EqualFold(actual, value)
}
