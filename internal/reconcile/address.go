// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package reconcile

import (
	"strings"
	"unicode"

	"github.com/cfmakers/doorman/internal/waiverforever"
)

// IsFamilyPlan reports whether planName is a Wix family membership plan.
// When configured is non-empty (from FAMILY_PLAN_NAMES), planName must match
// one of the listed names case-insensitively. When configured is empty, any
// plan name containing "family" (case-insensitive) qualifies.
func IsFamilyPlan(planName string, configured []string) bool {
	plan := strings.TrimSpace(planName)
	if plan == "" {
		return false
	}
	if len(configured) == 0 {
		return strings.Contains(strings.ToLower(plan), "family")
	}
	for _, want := range configured {
		if strings.EqualFold(plan, strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}

// normAddress is a postal address broken into canonical parts for in-memory
// household matching. It is never persisted, logged, or sent to Discord.
type normAddress struct {
	poBox      string // non-empty when the address is a PO Box
	houseNum   string // leading street number (exact match required)
	street     string // canonicalized full street (directionals + base + suffix)
	streetBase string // street without trailing suffix (for omitted-suffix & typo checks)
	suffix     string // canonicalized trailing street suffix, or ""
	unit       string // normalized apartment/unit identifier, or ""
	city       string
	state      string // 2-letter lowercase US state code when recognized
	zip5       string // first 5 digits of postal code
}

// parseAddress normalizes a WaiverForever address into comparable parts.
// It handles both structured address fields (Line1/Line2/City/State/Zip) and
// single-line comma-separated strings in Line1.
func parseAddress(a waiverforever.Address) normAddress {
	line1 := strings.TrimSpace(a.Line1)
	line2 := strings.TrimSpace(a.Line2)
	city := strings.TrimSpace(a.City)
	state := strings.TrimSpace(a.State)
	zip := strings.TrimSpace(a.Zip)

	// Single-line free-text fallback: "12 Oak St #2, Wilmington, NC 28401"
	if city == "" && state == "" && zip == "" && strings.Contains(line1, ",") {
		line1, line2, city, state, zip = splitSingleLine(line1, line2)
	}

	var out normAddress
	out.zip5 = extractZip5(zip)
	out.state = normState(state)
	out.city = NormName(city)

	// Normalize street lines.
	if box, ok := extractPOBox(line1 + " " + line2); ok {
		out.poBox = box
		return out
	}

	if line2 != "" {
		out.unit = extractUnitValue(line2)
	}

	streetLine, inlineUnit := splitInlineUnit(line1)
	if out.unit == "" {
		out.unit = inlineUnit
	}

	tokens := addressTokens(streetLine)
	if len(tokens) < 2 || !startsWithDigit(tokens[0]) {
		return out
	}
	out.houseNum = tokens[0]
	body := tokens[1:]

	// Canonicalize directionals and suffixes.
	canon := make([]string, len(body))
	for i, tok := range body {
		if d, ok := dirMap[tok]; ok && (i == 0 || i == len(body)-1) {
			canon[i] = d
		} else {
			canon[i] = tok
		}
	}
	// Check trailing directional after a suffix (e.g. "Main St NW").
	var trailingDir string
	if len(canon) >= 2 {
		if _, isDir := dirValues[canon[len(canon)-1]]; isDir {
			if s, ok := suffixMap[canon[len(canon)-2]]; ok {
				trailingDir = canon[len(canon)-1]
				canon[len(canon)-2] = s
				out.suffix = s
				out.streetBase = strings.Join(canon[:len(canon)-2], " ")
				if trailingDir != "" && out.streetBase != "" {
					out.streetBase += " " + trailingDir
				}
			}
		}
	}
	if out.suffix == "" && len(canon) >= 2 {
		if s, ok := suffixMap[canon[len(canon)-1]]; ok {
			canon[len(canon)-1] = s
			out.suffix = s
			out.streetBase = strings.Join(canon[:len(canon)-1], " ")
		}
	}
	out.street = strings.Join(canon, " ")
	if out.streetBase == "" {
		out.streetBase = out.street
	}
	return out
}

// matchAddress scores how likely a and b represent the same household address.
// Returns (score, true) when they match with high confidence, else (0, false).
//
// Safeguards against false positives:
//   - House numbers (or PO Box numbers) must match exactly: neighbors never match.
//   - If both addresses specify a unit/apartment, units must match exactly.
//   - Location must agree: matching 5-digit ZIP when both present, else matching
//     state and city (within 1 edit).
func matchAddress(a, b normAddress) (float64, bool) {
	if !sameLocation(a, b) {
		return 0, false
	}
	if a.poBox != "" || b.poBox != "" {
		if a.poBox != "" && a.poBox == b.poBox {
			return 1.0, true
		}
		return 0, false
	}
	if a.houseNum == "" || b.houseNum == "" || a.houseNum != b.houseNum {
		return 0, false
	}
	if a.street == "" || b.street == "" {
		return 0, false
	}
	// Unit guard: different units in the same building are different households.
	if a.unit != "" && b.unit != "" && a.unit != b.unit {
		return 0, false
	}
	unitOmitted := (a.unit == "") != (b.unit == "")

	// Suffix guard: if both specified a street suffix and they disagree
	// (e.g. "12 Oak Lane" vs "12 Oak Court"), reject.
	if a.suffix != "" && b.suffix != "" && a.suffix != b.suffix {
		return 0, false
	}

	// Exact street or exact base (when one side omitted the suffix).
	if a.street == b.street || a.streetBase == b.streetBase {
		if unitOmitted {
			return 0.90, true
		}
		return 1.0, true
	}

	// Fuzzy typo tolerance on the street base name (Damerau-Levenshtein so a
	// single adjacent transposition like "Pien"/"Pine" counts as 1 edit).
	minLen := min(len([]rune(a.streetBase)), len([]rune(b.streetBase)))
	if minLen < 4 {
		return 0, false
	}
	maxDist := 1
	if minLen >= 7 {
		maxDist = 2
	}
	if damerauDistance(a.streetBase, b.streetBase) <= maxDist {
		if unitOmitted {
			return 0.80, true
		}
		return 0.85, true
	}
	return 0, false
}

// sameLocation checks that two addresses agree on ZIP5, or on city + state
// when ZIP5 isn't available on both sides.
func sameLocation(a, b normAddress) bool {
	if a.zip5 != "" && b.zip5 != "" {
		return a.zip5 == b.zip5
	}
	if a.city != "" && b.city != "" && a.state != "" && b.state != "" {
		return a.state == b.state && damerauDistance(a.city, b.city) <= 1
	}
	return false
}

// splitSingleLine parses comma-separated single-line addresses like
// "12 Oak Lane, Wilmington NC", "12 Oak St #2, Wilmington, NC 28401-1234", or
// "12 Oak St, Apt 4B, Wilmington, North Carolina 28401".
func splitSingleLine(raw, existingLine2 string) (line1, line2, city, state, zip string) {
	parts := strings.Split(raw, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	// Strip empty trailing parts.
	for len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) < 2 {
		return raw, existingLine2, "", "", ""
	}

	// Pull zip and state off the last segment.
	last := parts[len(parts)-1]
	last, zip = popTrailingZip(last)
	last, state = popTrailingState(last)

	// If nothing remains in last, city is the previous segment (when >= 3 parts).
	rest := parts[:len(parts)-1]
	if last != "" {
		city = last
	} else if len(rest) >= 2 {
		city = rest[len(rest)-1]
		rest = rest[:len(rest)-1]
	}

	line1 = rest[0]
	line2 = existingLine2
	if len(rest) > 1 {
		extra := strings.Join(rest[1:], " ")
		if line2 == "" {
			line2 = extra
		} else {
			line2 = extra + " " + line2
		}
	}
	return line1, line2, city, state, zip
}

func popTrailingZip(s string) (rest, zip string) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return "", ""
	}
	if z := extractZip5(fields[len(fields)-1]); z != "" && isZipToken(fields[len(fields)-1]) {
		return strings.Join(fields[:len(fields)-1], " "), z
	}
	return s, ""
}

func isZipToken(tok string) bool {
	digits := 0
	for _, r := range tok {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r == '-':
		default:
			return false
		}
	}
	return digits == 5 || digits == 9
}

func popTrailingState(s string) (rest, state string) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return "", ""
	}
	// Check 3-word ("District of Columbia") and 2-word ("North Carolina") states first.
	for n := 3; n >= 1; n-- {
		if len(fields) < n {
			continue
		}
		cand := strings.Join(fields[len(fields)-n:], " ")
		if code := normState(cand); code != "" {
			return strings.Join(fields[:len(fields)-n], " "), code
		}
	}
	return s, ""
}

func extractZip5(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
			if b.Len() == 5 {
				return b.String()
			}
		} else if b.Len() > 0 {
			break
		}
	}
	return ""
}

func normState(s string) string {
	n := NormName(s)
	if n == "" {
		return ""
	}
	if code, ok := stateMap[n]; ok {
		return code
	}
	if len(n) == 2 && validStateCode[n] {
		return n
	}
	return ""
}

func extractPOBox(s string) (string, bool) {
	toks := addressTokens(s)
	for i := 0; i < len(toks); i++ {
		if toks[i] == "po" && i+2 < len(toks) && toks[i+1] == "box" {
			return toks[i+2], true
		}
		if toks[i] == "p" && i+3 < len(toks) && toks[i+1] == "o" && toks[i+2] == "box" {
			return toks[i+3], true
		}
		if toks[i] == "post" && i+3 < len(toks) && toks[i+1] == "office" && toks[i+2] == "box" {
			return toks[i+3], true
		}
	}
	return "", false
}

// splitInlineUnit pulls a trailing unit designation ("Apt 4B", "#2", "Unit 10")
// off line1, returning the street portion and normalized unit value.
func splitInlineUnit(line1 string) (street, unit string) {
	// Handle "#" attached to a unit ("12 Oak St #4B" or "12 Oak St # 4B").
	if idx := strings.IndexByte(line1, '#'); idx >= 0 {
		left := strings.TrimSpace(line1[:idx])
		right := strings.TrimSpace(line1[idx+1:])
		if left != "" && right != "" {
			return left, extractUnitValue(right)
		}
	}
	toks := addressTokens(line1)
	for i := 2; i < len(toks); i++ {
		if unitKeywords[toks[i]] && i+1 < len(toks) {
			return strings.Join(toks[:i], " "), strings.Join(toks[i+1:], "")
		}
	}
	return line1, ""
}

func extractUnitValue(s string) string {
	s = strings.ReplaceAll(s, "#", " ")
	toks := addressTokens(s)
	if len(toks) == 0 {
		return ""
	}
	if unitKeywords[toks[0]] && len(toks) > 1 {
		toks = toks[1:]
	}
	return strings.Join(toks, "")
}

func addressTokens(s string) []string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	return strings.Fields(b.String())
}

func startsWithDigit(s string) bool {
	return len(s) > 0 && s[0] >= '0' && s[0] <= '9'
}

// damerauDistance is the optimal string alignment (restricted Damerau-Levenshtein)
// distance between a and b, in runes: substitutions, insertions, deletions, and
// adjacent transpositions ("pien" <-> "pine") each cost 1.
func damerauDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	d := make([][]int, la+1)
	for i := range d {
		d[i] = make([]int, lb+1)
		d[i][0] = i
	}
	for j := 0; j <= lb; j++ {
		d[0][j] = j
	}
	for i := 1; i <= la; i++ {
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			v := min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				v = min(v, d[i-2][j-2]+1)
			}
			d[i][j] = v
		}
	}
	return d[la][lb]
}

var unitKeywords = map[string]bool{
	"apt": true, "apartment": true, "unit": true, "ste": true, "suite": true,
	"lot": true, "bldg": true, "building": true, "fl": true, "floor": true,
	"rm": true, "room": true, "no": true, "num": true,
}

var dirMap = map[string]string{
	"n": "north", "north": "north",
	"s": "south", "south": "south",
	"e": "east", "east": "east",
	"w": "west", "west": "west",
	"ne": "northeast", "northeast": "northeast",
	"nw": "northwest", "northwest": "northwest",
	"se": "southeast", "southeast": "southeast",
	"sw": "southwest", "southwest": "southwest",
}

var dirValues = map[string]bool{
	"north": true, "south": true, "east": true, "west": true,
	"northeast": true, "northwest": true, "southeast": true, "southwest": true,
}

var suffixMap = map[string]string{
	"st": "street", "str": "street", "street": "street",
	"rd": "road", "road": "road",
	"dr": "drive", "drv": "drive", "drive": "drive",
	"ln": "lane", "lane": "lane",
	"ave": "avenue", "av": "avenue", "avenue": "avenue",
	"ct": "court", "crt": "court", "court": "court",
	"blvd": "boulevard", "boulevard": "boulevard",
	"pl": "place", "place": "place",
	"cir": "circle", "crcl": "circle", "circle": "circle",
	"trl": "trail", "trail": "trail",
	"pkwy": "parkway", "pky": "parkway", "parkway": "parkway",
	"hwy": "highway", "highway": "highway",
	"ter": "terrace", "terr": "terrace", "terrace": "terrace",
	"way": "way", "wy": "way",
	"loop": "loop",
	"xing": "crossing", "crossing": "crossing",
	"pt": "point", "point": "point",
	"rdg": "ridge", "ridge": "ridge",
	"sq": "square", "square": "square",
	"cv": "cove", "cove": "cove",
	"pass": "pass",
	"run":  "run",
	"bend": "bend",
	"bnd":  "bend",
	"crk":  "creek", "creek": "creek",
	"vw": "view", "view": "view",
	"hts": "heights", "heights": "heights",
}

var stateMap = map[string]string{
	"alabama": "al", "alaska": "ak", "arizona": "az", "arkansas": "ar",
	"california": "ca", "colorado": "co", "connecticut": "ct", "delaware": "de",
	"district of columbia": "dc", "florida": "fl", "georgia": "ga", "hawaii": "hi",
	"idaho": "id", "illinois": "il", "indiana": "in", "iowa": "ia",
	"kansas": "ks", "kentucky": "ky", "louisiana": "la", "maine": "me",
	"maryland": "md", "massachusetts": "ma", "michigan": "mi", "minnesota": "mn",
	"mississippi": "ms", "missouri": "mo", "montana": "mt", "nebraska": "ne",
	"nevada": "nv", "new hampshire": "nh", "new jersey": "nj", "new mexico": "nm",
	"new york": "ny", "north carolina": "nc", "north dakota": "nd", "ohio": "oh",
	"oklahoma": "ok", "oregon": "or", "pennsylvania": "pa", "rhode island": "ri",
	"south carolina": "sc", "south dakota": "sd", "tennessee": "tn", "texas": "tx",
	"utah": "ut", "vermont": "vt", "virginia": "va", "washington": "wa",
	"west virginia": "wv", "wisconsin": "wi", "wyoming": "wy",
}

var validStateCode = func() map[string]bool {
	m := make(map[string]bool, len(stateMap))
	for _, code := range stateMap {
		m[code] = true
	}
	return m
}()
