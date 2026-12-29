package notify

import (
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// MediaKind classifies an uploaded media item for grouping and rich formatting.
type MediaKind string

const (
	MediaKindShow  MediaKind = "show"
	MediaKindMovie MediaKind = "movie"
)

// ParsedMedia holds normalized title/season/episode metadata extracted from remote/file paths.
type ParsedMedia struct {
	Kind         MediaKind
	GroupKey     string
	Title        string
	Year         string
	Category     string
	Season       int
	Episode      int
	EpisodeEnd   int
	HasSeason    bool
	HasEpisode   bool
	Resolution   string
	Quality      string
	ReleaseGroup string
	SourceTag    string
}

var (
	reTMDBTag     = regexp.MustCompile(`(?i)\s*[\{\[]\s*(?:tmdb|tmdbid|imdb|imdbid|tvdb|tvdbid)[\s=:\-]*[^\s\}\]]+\s*[\}\]]`)
	reBracketTag  = regexp.MustCompile(`\s*\[[^\]]*\]`)
	reYearParen   = regexp.MustCompile(`[\(\[（]((?:19|20)\d{2})[\)\]）]`)
	reYearToken   = regexp.MustCompile(`(?:^|[\s._\-])((?:19|20)\d{2})(?:$|[\s._\-])`)
	reSeasonDir   = regexp.MustCompile(`(?i)^(?:season\s*(\d{1,3})|s(\d{1,3})|第\s*(\d{1,3})\s*季|specials?|sps?)$`)
	reSxxExx      = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])S(\d{1,3})[\s._\-]*E(\d{1,4})(?:[\s._\-]*(?:E|-)[\s._\-]*(\d{1,4}))?(?:$|[\s._\-\]\),])`)
	reNxNN        = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(\d{1,2})x(\d{1,3})(?:-(\d{1,3}))?(?:$|[\s._\-\]\),])`)
	reCNSeasonEp  = regexp.MustCompile(`第\s*(\d{1,2})\s*季[\s._\-]*第\s*(\d{1,4})\s*[集话話期]`)
	reCNEpOnly    = regexp.MustCompile(`第\s*(\d{1,4})\s*[集话話期]`)
	reEpOnly      = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:EP|E)(\d{1,4})(?:[\s._\-]*-[\s._\-]*(?:EP|E)?(\d{1,4}))?(?:$|[\s._\-\]\),])`)
	reResolution  = regexp.MustCompile(`(?i)(?:^|[\s._\-\(\[])(2160p|4k|1440p|1080p|1080i|720p|576p|480p)(?:$|[\s._\-\)\]])`)
	reQualityTag  = regexp.MustCompile(`(?i)(?:^|[\s._\-\(\[])(NF|NETFLIX|AMZN|DSNP|ATVP|HMAX|MAX|HBO|YOUKU|YK|IQIYI|IQ|MGTV|BILI|BILIBILI|CR|HIDIVE|WEB[\s._\-]?DL|WEBRip|BluRay|Blu[\s._\-]?Ray|BDRip|Remux|HDTV|DVDRip|2160p|4k|1440p|1080p|1080i|720p|576p|480p|HDR10\+|HDR10|HDR|DoVi|DV|HLG|EDR|HQ|10bit|8bit|HEVC|H\.?265|x265|AVC|H\.?264|x264|AV1|DTS[\s._\-]?HD(?:[\s._\-]?MA)?|TrueHD|Atmos|DDP(?:[\s._\-]?[257]\.?[01])?|EAC3(?:[\s._\-]?[257]\.?[01])?|AC3|DD5\.1|DTS|FLAC|AAC|Opus|LPCM)(?:$|[\s._\-\)\]])`)
	reReleaseGrp  = regexp.MustCompile(`-([A-Za-z][A-Za-z0-9@]{1,20})$`)
	reNonGroupTag = regexp.MustCompile(`(?i)^(?:dl|ray|rip|hd|ma|web|at|hq|hdr\d*|dv|dovi|hlg|edr|hevc|avc|av1|h26[45]|x26[45]|aac|ac3|eac3|ddp|dts|flac|opus|lpcm|10bit|8bit|2160p|1440p|1080p|1080i|720p|576p|480p|4k|remux|bluray|webrip|bdrip|hdtv|nf|yk|iq)$`)
	reMultiSpace  = regexp.MustCompile(`\s+`)
	reCleanSuffix = regexp.MustCompile(`[\s._\-]+$`)
	reNonKey      = regexp.MustCompile(`[\s._\-:：·,，!！?？'"“”‘’()（）\[\]{}]+`)
	reMovieDash   = regexp.MustCompile(`\s+-\s+(?:\d{3,4}[pi]|4k|web|bluray|bdrip|remux|hdr|dv|h26[45]|hevc|avc|x26[45]|aac|dts|eac3|ddp).*`)
)

var genericCategoryDirs = map[string]struct{}{
	"media": {}, "strm": {}, "cloudmedia": {}, "cloud": {}, "115": {}, "video": {}, "videos": {},
	"anime": {}, "tv": {}, "show": {}, "shows": {}, "series": {}, "movie": {}, "movies": {},
	"film": {}, "films": {}, "download": {}, "downloads": {}, "upload": {}, "uploads": {},
	"library": {}, "sync": {}, "share": {}, "shared": {}, "other": {}, "others": {},
}

// ParseMediaInfo infers whether a file belongs to a TV show or movie and extracts grouping metadata.
func ParseMediaInfo(remotePath, fileName string) ParsedMedia {
	normPath := strings.ReplaceAll(strings.TrimSpace(remotePath), "\\", "/")
	if fileName == "" {
		fileName = filepath.Base(normPath)
	}
	stem := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	if stem == "" {
		stem = fileName
	}

	dirSeason, showDirName, inSeasonDir := inspectParentDirs(normPath)
	res := extractResolution(stem)
	quality := extractQuality(stem)
	group := extractReleaseGroup(stem)
	category := extractCategory(normPath, inSeasonDir)

	// 1. Standard S01E02 / S01E01E02 / S01E01-E02 pattern
	if m := reSxxExx.FindStringSubmatchIndex(stem); m != nil {
		s, _ := strconv.Atoi(stem[m[2]:m[3]])
		ep, _ := strconv.Atoi(stem[m[4]:m[5]])
		epEnd := 0
		if m[6] >= 0 {
			if n, err := strconv.Atoi(stem[m[6]:m[7]]); err == nil && n > ep {
				epEnd = n
			}
		}
		rawTitle := stem[:m[0]]
		if inSeasonDir && showDirName != "" {
			rawTitle = showDirName
		} else if cleanTitle(rawTitle) == "" && showDirName != "" {
			rawTitle = showDirName
		}
		title, year := extractTitleAndYear(rawTitle)
		if title == "" {
			title = cleanTitle(stem)
		}
		return ParsedMedia{
			Kind:         MediaKindShow,
			GroupKey:     showGroupKey(title),
			Title:        title,
			Year:         year,
			Category:     category,
			Season:       s,
			Episode:      ep,
			EpisodeEnd:   epEnd,
			HasSeason:    true,
			HasEpisode:   true,
			Resolution:   res,
			Quality:      quality,
			ReleaseGroup: group,
		}
	}

	// 2. 1x05 / 1x05-06 pattern
	if m := reNxNN.FindStringSubmatchIndex(stem); m != nil {
		s, _ := strconv.Atoi(stem[m[2]:m[3]])
		ep, _ := strconv.Atoi(stem[m[4]:m[5]])
		epEnd := 0
		if m[6] >= 0 {
			if n, err := strconv.Atoi(stem[m[6]:m[7]]); err == nil && n > ep {
				epEnd = n
			}
		}
		rawTitle := stem[:m[0]]
		if inSeasonDir && showDirName != "" {
			rawTitle = showDirName
		} else if cleanTitle(rawTitle) == "" && showDirName != "" {
			rawTitle = showDirName
		}
		title, year := extractTitleAndYear(rawTitle)
		if title == "" {
			title = cleanTitle(stem)
		}
		return ParsedMedia{
			Kind:         MediaKindShow,
			GroupKey:     showGroupKey(title),
			Title:        title,
			Year:         year,
			Category:     category,
			Season:       s,
			Episode:      ep,
			EpisodeEnd:   epEnd,
			HasSeason:    true,
			HasEpisode:   true,
			Resolution:   res,
			Quality:      quality,
			ReleaseGroup: group,
		}
	}

	// 3. Chinese "第X季 第Y集" pattern
	if m := reCNSeasonEp.FindStringSubmatchIndex(stem); m != nil {
		s, _ := strconv.Atoi(stem[m[2]:m[3]])
		ep, _ := strconv.Atoi(stem[m[4]:m[5]])
		rawTitle := stem[:m[0]]
		if inSeasonDir && showDirName != "" {
			rawTitle = showDirName
		}
		title, year := extractTitleAndYear(rawTitle)
		if title == "" {
			title = cleanTitle(stem)
		}
		return ParsedMedia{
			Kind:         MediaKindShow,
			GroupKey:     showGroupKey(title),
			Title:        title,
			Year:         year,
			Category:     category,
			Season:       s,
			Episode:      ep,
			HasSeason:    true,
			HasEpisode:   true,
			Resolution:   res,
			Quality:      quality,
			ReleaseGroup: group,
		}
	}

	// 4. Chinese "第Y集/话/期" pattern (optionally inside Season folder)
	if m := reCNEpOnly.FindStringSubmatchIndex(stem); m != nil {
		ep, _ := strconv.Atoi(stem[m[2]:m[3]])
		s := 1
		if inSeasonDir && dirSeason >= 0 {
			s = dirSeason
		}
		rawTitle := stem[:m[0]]
		if inSeasonDir && showDirName != "" {
			rawTitle = showDirName
		}
		title, year := extractTitleAndYear(rawTitle)
		if title == "" {
			title = cleanTitle(showDirName)
		}
		if title == "" {
			title = cleanTitle(stem)
		}
		return ParsedMedia{
			Kind:         MediaKindShow,
			GroupKey:     showGroupKey(title),
			Title:        title,
			Year:         year,
			Category:     category,
			Season:       s,
			Episode:      ep,
			HasSeason:    true,
			HasEpisode:   true,
			Resolution:   res,
			Quality:      quality,
			ReleaseGroup: group,
		}
	}

	// 5. File inside a Season folder (e.g. /Show (2024)/Season 1/EP03.mkv)
	if inSeasonDir && showDirName != "" {
		title, year := extractTitleAndYear(showDirName)
		ep := 0
		epEnd := 0
		hasEp := false
		if m := reEpOnly.FindStringSubmatchIndex(stem); m != nil {
			ep, _ = strconv.Atoi(stem[m[2]:m[3]])
			hasEp = true
			if m[4] >= 0 {
				if n, err := strconv.Atoi(stem[m[4]:m[5]]); err == nil && n > ep {
					epEnd = n
				}
			}
		}
		return ParsedMedia{
			Kind:         MediaKindShow,
			GroupKey:     showGroupKey(title),
			Title:        title,
			Year:         year,
			Category:     category,
			Season:       dirSeason,
			Episode:      ep,
			EpisodeEnd:   epEnd,
			HasSeason:    true,
			HasEpisode:   hasEp,
			Resolution:   res,
			Quality:      quality,
			ReleaseGroup: group,
		}
	}

	// 6. Fallback: Movie (group multi-version movies in the same title/year folder together).
	movieBase := stem
	// Strip trailing quality info after " - " (e.g. "哈利·波特与火焰杯 (2005) - 2160P").
	movieBase = reMovieDash.ReplaceAllString(movieBase, "")
	title, year := extractTitleAndYear(movieBase)
	if title == "" {
		title = cleanTitle(stem)
	}
	// If parent folder matches the movie title (or carries TMDB tag), prefer parent folder's clean title/year.
	parentDir := immediateParentDir(normPath)
	if parentDir != "" && strings.Contains(strings.ToLower(parentDir), "tmdb") {
		pTitle, pYear := extractTitleAndYear(parentDir)
		if pTitle != "" {
			title = pTitle
			if pYear != "" {
				year = pYear
			}
		}
	}
	key := "movie:" + normalizeKey(title)
	if year != "" {
		key += ":" + year
	}
	return ParsedMedia{
		Kind:         MediaKindMovie,
		GroupKey:     key,
		Title:        title,
		Year:         year,
		Category:     extractMovieCategory(normPath, title),
		Resolution:   res,
		Quality:      quality,
		ReleaseGroup: group,
	}
}

func inspectParentDirs(normPath string) (season int, showDir string, inSeasonDir bool) {
	dir := strings.TrimSuffix(filepath.ToSlash(filepath.Dir(normPath)), "/")
	if dir == "" || dir == "." || dir == "/" {
		return 0, "", false
	}
	parts := strings.Split(strings.TrimLeft(dir, "/"), "/")
	if len(parts) == 0 {
		return 0, "", false
	}
	last := strings.TrimSpace(parts[len(parts)-1])
	if m := reSeasonDir.FindStringSubmatch(last); m != nil {
		inSeasonDir = true
		lower := strings.ToLower(last)
		if strings.HasPrefix(lower, "special") {
			season = 0
		} else {
			for i := 1; i <= 3; i++ {
				if m[i] != "" {
					season, _ = strconv.Atoi(m[i])
					break
				}
			}
		}
		if len(parts) >= 2 {
			showDir = strings.TrimSpace(parts[len(parts)-2])
		}
		return season, showDir, true
	}
	return 0, last, false
}

func immediateParentDir(normPath string) string {
	dir := strings.TrimSuffix(filepath.ToSlash(filepath.Dir(normPath)), "/")
	if dir == "" || dir == "." || dir == "/" {
		return ""
	}
	parts := strings.Split(strings.TrimLeft(dir, "/"), "/")
	if len(parts) == 0 {
		return ""
	}
	return strings.TrimSpace(parts[len(parts)-1])
}

func extractResolution(s string) string {
	if m := reResolution.FindStringSubmatch(s); m != nil {
		r := strings.ToUpper(m[1])
		if r == "4K" {
			return "4K"
		}
		return strings.ToLower(m[1])
	}
	return ""
}

func extractQuality(stem string) string {
	// Walk matches with index advancing only to end of the captured token so adjacent
	// delimiter-separated tags (e.g. "1080p.NF.WEB-DL.x264.DDP.5.1") all match.
	seen := make(map[string]struct{})
	var out []string
	pos := 0
	for pos < len(stem) {
		m := reQualityTag.FindStringSubmatchIndex(stem[pos:])
		if m == nil {
			break
		}
		tok := normalizeQualityToken(stem[pos+m[2] : pos+m[3]])
		if tok != "" {
			key := strings.ToLower(tok)
			if _, dup := seen[key]; !dup {
				seen[key] = struct{}{}
				out = append(out, tok)
			}
		}
		next := pos + m[3]
		if next <= pos {
			next = pos + 1
		}
		pos = next
	}
	return strings.Join(out, " ")
}

func normalizeQualityToken(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(s)
	s = reMultiSpace.ReplaceAllString(s, " ")
	upper := strings.ToUpper(s)
	switch {
	case upper == "4K":
		return "4K"
	case upper == "2160P" || upper == "1440P" || upper == "1080P" || upper == "1080I" || upper == "720P" || upper == "576P" || upper == "480P":
		return strings.ToLower(upper)
	case upper == "WEB DL":
		return "WEB-DL"
	case upper == "WEBRIP":
		return "WEBRip"
	case upper == "BLU RAY" || upper == "BLURAY":
		return "BluRay"
	case upper == "BDRIP":
		return "BDRip"
	case upper == "REMUX":
		return "Remux"
	case upper == "DVDRIP":
		return "DVDRip"
	case upper == "DTS HD MA":
		return "DTS-HD MA"
	case upper == "DTS HD":
		return "DTS-HD"
	case upper == "TRUEHD":
		return "TrueHD"
	case upper == "ATMOS":
		return "Atmos"
	case upper == "DOVI" || upper == "DV":
		return "DV"
	case upper == "H 265" || upper == "H265":
		return "H265"
	case upper == "H 264" || upper == "H264":
		return "H264"
	case upper == "X265":
		return "x265"
	case upper == "X264":
		return "x264"
	case upper == "10BIT":
		return "10bit"
	case upper == "8BIT":
		return "8bit"
	case upper == "NETFLIX":
		return "NF"
	case upper == "BILIBILI":
		return "BILI"
	case upper == "IQIYI":
		return "IQ"
	case strings.HasPrefix(upper, "DDP"):
		rest := strings.TrimSpace(strings.TrimPrefix(upper, "DDP"))
		rest = strings.ReplaceAll(rest, " ", ".")
		if rest == "51" {
			rest = "5.1"
		} else if rest == "71" {
			rest = "7.1"
		} else if rest == "20" {
			rest = "2.0"
		}
		if rest != "" {
			return "DDP " + rest
		}
		return "DDP"
	case strings.HasPrefix(upper, "EAC3"):
		rest := strings.TrimSpace(strings.TrimPrefix(upper, "EAC3"))
		if rest != "" {
			return "EAC3 " + rest
		}
		return "EAC3"
	case upper == "OPUS":
		return "Opus"
	default:
		return upper
	}
}

func extractReleaseGroup(stem string) string {
	cleaned := strings.TrimSpace(stem)
	// Ignore trailing bracket tags when looking for "-GROUP".
	if m := reReleaseGrp.FindStringSubmatch(cleaned); m != nil {
		grp := m[1]
		if !reNonGroupTag.MatchString(grp) {
			return grp
		}
	}
	return ""
}

func extractCategory(normPath string, inSeasonDir bool) string {
	dir := strings.TrimSuffix(filepath.ToSlash(filepath.Dir(normPath)), "/")
	if dir == "" || dir == "." || dir == "/" {
		return ""
	}
	parts := strings.Split(strings.TrimLeft(dir, "/"), "/")
	// Strip Season dir and show dir from the tail.
	end := len(parts)
	if inSeasonDir && end >= 2 {
		end -= 2
	} else if end >= 1 {
		// If the immediate parent looks like a show folder (contains year or tmdb tag), skip it too.
		last := parts[end-1]
		if reYearParen.MatchString(last) || strings.Contains(strings.ToLower(last), "tmdb") {
			end--
		}
	}
	for i := end - 1; i >= 0; i-- {
		seg := strings.TrimSpace(parts[i])
		if seg == "" || reSeasonDir.MatchString(seg) {
			continue
		}
		if _, skip := genericCategoryDirs[strings.ToLower(seg)]; skip {
			continue
		}
		return seg
	}
	return ""
}

func extractMovieCategory(normPath, title string) string {
	dir := strings.TrimSuffix(filepath.ToSlash(filepath.Dir(normPath)), "/")
	if dir == "" || dir == "." || dir == "/" {
		return ""
	}
	parts := strings.Split(strings.TrimLeft(dir, "/"), "/")
	titleKey := normalizeKey(title)
	for i := len(parts) - 1; i >= 0; i-- {
		seg := strings.TrimSpace(parts[i])
		if seg == "" {
			continue
		}
		if _, skip := genericCategoryDirs[strings.ToLower(seg)]; skip {
			continue
		}
		pTitle, _ := extractTitleAndYear(seg)
		if titleKey != "" && normalizeKey(pTitle) == titleKey {
			continue
		}
		if strings.Contains(strings.ToLower(seg), "tmdb") || (i == len(parts)-1 && reYearParen.MatchString(seg)) {
			continue
		}
		return seg
	}
	return ""
}

func extractTitleAndYear(raw string) (title, year string) {
	cleaned := reTMDBTag.ReplaceAllString(raw, " ")
	cleaned = reBracketTag.ReplaceAllString(cleaned, " ")
	if m := reYearParen.FindStringSubmatchIndex(cleaned); m != nil {
		year = cleaned[m[2]:m[3]]
		cleaned = cleaned[:m[0]]
	} else if m := reYearToken.FindStringSubmatchIndex(cleaned); m != nil {
		// Only peel trailing year tokens so titles starting with a year (e.g. "2012") stay intact.
		if m[0] > 0 {
			year = cleaned[m[2]:m[3]]
			cleaned = cleaned[:m[0]]
		}
	}
	title = cleanTitle(cleaned)
	return title, year
}

func cleanTitle(raw string) string {
	s := reTMDBTag.ReplaceAllString(raw, " ")
	s = strings.NewReplacer(".", " ", "_", " ").Replace(s)
	s = reCleanSuffix.ReplaceAllString(s, "")
	s = reMultiSpace.ReplaceAllString(strings.TrimSpace(s), " ")
	s = strings.Trim(s, " -–—")
	return s
}

func showGroupKey(title string) string {
	k := normalizeKey(title)
	if k == "" {
		return "show:unknown"
	}
	return "show:" + k
}

func normalizeKey(s string) string {
	return reNonKey.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "")
}

// formatEpisodeSummary compresses season/episode tuples into concise readable labels, e.g.
// "S01E17–E19, E21" or "S01E11 · S02E09".
func formatEpisodeSummary(items []ParsedMedia) string {
	seasonEps := make(map[int]map[int]struct{})
	hasAny := false
	for _, it := range items {
		if !it.HasSeason || !it.HasEpisode {
			continue
		}
		hasAny = true
		set, ok := seasonEps[it.Season]
		if !ok {
			set = make(map[int]struct{})
			seasonEps[it.Season] = set
		}
		end := it.Episode
		if it.EpisodeEnd > it.Episode && it.EpisodeEnd-it.Episode <= 200 {
			end = it.EpisodeEnd
		}
		for e := it.Episode; e <= end; e++ {
			set[e] = struct{}{}
		}
	}
	if !hasAny {
		return ""
	}
	seasons := make([]int, 0, len(seasonEps))
	for s := range seasonEps {
		seasons = append(seasons, s)
	}
	sort.Ints(seasons)

	parts := make([]string, 0, len(seasons))
	for _, s := range seasons {
		eps := make([]int, 0, len(seasonEps[s]))
		for e := range seasonEps[s] {
			eps = append(eps, e)
		}
		sort.Ints(eps)
		ranges := compressRanges(eps)
		prefix := formatSeasonCode(s)
		if len(seasons) == 1 && len(ranges) > 1 {
			parts = append(parts, prefix+ranges[0]+", "+strings.Join(ranges[1:], ", "))
		} else if len(ranges) > 1 {
			parts = append(parts, prefix+" "+strings.Join(ranges, ", "))
		} else {
			parts = append(parts, prefix+ranges[0])
		}
	}
	return strings.Join(parts, " · ")
}

func compressRanges(nums []int) []string {
	if len(nums) == 0 {
		return nil
	}
	var out []string
	start, prev := nums[0], nums[0]
	flush := func() {
		if start == prev {
			out = append(out, formatEpCode(start))
		} else {
			out = append(out, formatEpCode(start)+"–"+formatEpCode(prev))
		}
	}
	for _, n := range nums[1:] {
		if n == prev+1 {
			prev = n
			continue
		}
		flush()
		start, prev = n, n
	}
	flush()
	return out
}

func formatSeasonCode(s int) string {
	if s < 100 {
		return "S" + pad2(s)
	}
	return "S" + strconv.Itoa(s)
}

func formatEpCode(e int) string {
	if e < 100 {
		return "E" + pad2(e)
	}
	return "E" + strconv.Itoa(e)
}

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}
