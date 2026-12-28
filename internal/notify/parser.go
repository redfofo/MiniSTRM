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
	Kind       MediaKind
	GroupKey   string
	Title      string
	Year       string
	Season     int
	Episode    int
	EpisodeEnd int
	HasSeason  bool
	HasEpisode bool
	Resolution string
	SourceTag  string
}

var (
	reTMDBTag     = regexp.MustCompile(`(?i)\s*[\{\[]\s*(?:tmdb|tmdbid|imdb|imdbid|tvdb|tvdbid)[\s=:\-]*[^\s\}\]]+\s*[\}\]]`)
	reBracketTag  = regexp.MustCompile(`\s*\[[^\]]*\]`)
	reYearParen   = regexp.MustCompile(`[\(\[（]((?:19|20)\d{2})[\)\]）]`)
	reYearToken   = regexp.MustCompile(`(?:^|[\s._\-])((?:19|20)\d{2})(?:$|[\s._\-])`)
	reSeasonDir   = regexp.MustCompile(`(?i)^(?:season\s*(\d{1,3})|s(\d{1,3})|第\s*(\d{1,3})\s*季|specials?)$`)
	reSxxExx      = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])S(\d{1,3})[\s._\-]*E(\d{1,4})(?:[\s._\-]*(?:E|-)[\s._\-]*(\d{1,4}))?(?:$|[\s._\-\]\),])`)
	reNxNN        = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(\d{1,2})x(\d{1,3})(?:-(\d{1,3}))?(?:$|[\s._\-\]\),])`)
	reCNSeasonEp  = regexp.MustCompile(`第\s*(\d{1,2})\s*季[\s._\-]*第\s*(\d{1,4})\s*[集话話期]`)
	reCNEpOnly    = regexp.MustCompile(`第\s*(\d{1,4})\s*[集话話期]`)
	reEpOnly      = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:EP|E)(\d{1,4})(?:[\s._\-]*-[\s._\-]*(?:EP|E)?(\d{1,4}))?(?:$|[\s._\-\]\),])`)
	reResolution  = regexp.MustCompile(`(?i)(?:^|[\s._\-\(\[])(2160p|4k|1440p|1080p|1080i|720p|576p|480p)(?:$|[\s._\-\)\]])`)
	reMultiSpace  = regexp.MustCompile(`\s+`)
	reCleanSuffix = regexp.MustCompile(`[\s._\-]+$`)
	reNonKey      = regexp.MustCompile(`[\s._\-:：·,，!！?？'"“”‘’()（）\[\]{}]+`)
	reMovieDash   = regexp.MustCompile(`\s+-\s+(?:\d{3,4}[pi]|4k|web|bluray|bdrip|remux|hdr|dv|h26[45]|hevc|avc|x26[45]|aac|dts|eac3|ddp).*`)
)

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
			Kind:       MediaKindShow,
			GroupKey:   showGroupKey(title),
			Title:      title,
			Year:       year,
			Season:     s,
			Episode:    ep,
			EpisodeEnd: epEnd,
			HasSeason:  true,
			HasEpisode: true,
			Resolution: res,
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
			Kind:       MediaKindShow,
			GroupKey:   showGroupKey(title),
			Title:      title,
			Year:       year,
			Season:     s,
			Episode:    ep,
			EpisodeEnd: epEnd,
			HasSeason:  true,
			HasEpisode: true,
			Resolution: res,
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
			Kind:       MediaKindShow,
			GroupKey:   showGroupKey(title),
			Title:      title,
			Year:       year,
			Season:     s,
			Episode:    ep,
			HasSeason:  true,
			HasEpisode: true,
			Resolution: res,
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
			Kind:       MediaKindShow,
			GroupKey:   showGroupKey(title),
			Title:      title,
			Year:       year,
			Season:     s,
			Episode:    ep,
			HasSeason:  true,
			HasEpisode: true,
			Resolution: res,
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
			Kind:       MediaKindShow,
			GroupKey:   showGroupKey(title),
			Title:      title,
			Year:       year,
			Season:     dirSeason,
			Episode:    ep,
			EpisodeEnd: epEnd,
			HasSeason:  true,
			HasEpisode: hasEp,
			Resolution: res,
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
		Kind:       MediaKindMovie,
		GroupKey:   key,
		Title:      title,
		Year:       year,
		Resolution: res,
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
