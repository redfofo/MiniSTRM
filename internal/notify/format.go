package notify

import (
	"fmt"
	"html"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	telegramMaxMessageUnits = 3900 // Leave safe headroom under Telegram's 4096 UTF-16 code unit limit.
	maxDetailLinesPerGroup  = 25
	compactDetailLines      = 8
)

type groupedEntry struct {
	ev     UploadSTRMEvent
	parsed ParsedMedia
}

type mediaGroup struct {
	kind       MediaKind
	key        string
	title      string
	year       string
	entries    []groupedEntry
	totalSize  int64
	instantCnt int
	uploadCnt  int
}

// FormatUploadSTRMMessages groups uploaded+STRM events (merging multiple episodes of the same show
// into one show entry) and renders one or more Telegram HTML rich messages respecting the 4096 limit.
func FormatUploadSTRMMessages(events []UploadSTRMEvent) []string {
	if len(events) == 0 {
		return nil
	}
	deduped := dedupeEvents(events)
	groups := buildGroups(deduped)

	// Try full detail first; if too long for a single message, tighten details, then split by group.
	full := renderBatch(deduped, groups, maxDetailLinesPerGroup)
	if utf16Len(full) <= telegramMaxMessageUnits {
		return []string{full}
	}
	compact := renderBatch(deduped, groups, compactDetailLines)
	if utf16Len(compact) <= telegramMaxMessageUnits {
		return []string{compact}
	}
	minimal := renderBatch(deduped, groups, 0)
	if utf16Len(minimal) <= telegramMaxMessageUnits {
		return []string{minimal}
	}
	return splitGroupsIntoMessages(deduped, groups)
}

func dedupeEvents(events []UploadSTRMEvent) []UploadSTRMEvent {
	index := make(map[string]int, len(events))
	out := make([]UploadSTRMEvent, 0, len(events))
	for _, ev := range events {
		key := ev.RemotePath + "|" + ev.STRMPath
		if key == "|" {
			key = ev.FileName + "|" + ev.LocalPath
		}
		if idx, exists := index[key]; exists {
			out[idx] = ev
			continue
		}
		index[key] = len(out)
		out = append(out, ev)
	}
	return out
}

func buildGroups(events []UploadSTRMEvent) []*mediaGroup {
	byKey := make(map[string]*mediaGroup)
	order := make([]string, 0)
	for _, ev := range events {
		parsed := ParseMediaInfo(ev.RemotePath, ev.FileName)
		g, exists := byKey[parsed.GroupKey]
		if !exists {
			g = &mediaGroup{
				kind:  parsed.Kind,
				key:   parsed.GroupKey,
				title: parsed.Title,
				year:  parsed.Year,
			}
			byKey[parsed.GroupKey] = g
			order = append(order, parsed.GroupKey)
		} else {
			// Prefer a richer display title (e.g. one with a year) if available.
			if g.year == "" && parsed.Year != "" {
				g.year = parsed.Year
			}
			if g.title == "" && parsed.Title != "" {
				g.title = parsed.Title
			}
		}
		g.entries = append(g.entries, groupedEntry{ev: ev, parsed: parsed})
		g.totalSize += ev.Size
		if ev.InstantHit {
			g.instantCnt++
		} else {
			g.uploadCnt++
		}
	}

	groups := make([]*mediaGroup, 0, len(order))
	for _, k := range order {
		g := byKey[k]
		if g.kind == MediaKindShow {
			sort.SliceStable(g.entries, func(i, j int) bool {
				a, b := g.entries[i].parsed, g.entries[j].parsed
				if a.HasSeason != b.HasSeason {
					return a.HasSeason
				}
				if a.Season != b.Season {
					return a.Season < b.Season
				}
				if a.HasEpisode != b.HasEpisode {
					return a.HasEpisode
				}
				if a.Episode != b.Episode {
					return a.Episode < b.Episode
				}
				return g.entries[i].ev.FileName < g.entries[j].ev.FileName
			})
		} else {
			sort.SliceStable(g.entries, func(i, j int) bool {
				return g.entries[i].ev.FileName < g.entries[j].ev.FileName
			})
		}
		groups = append(groups, g)
	}
	return groups
}

func renderBatch(allEvents []UploadSTRMEvent, groups []*mediaGroup, maxDetails int) string {
	var b strings.Builder
	var totalSize int64
	var showCnt, movieCnt int
	var latest time.Time
	ruleSet := make(map[string]struct{})
	for _, g := range groups {
		totalSize += g.totalSize
		if g.kind == MediaKindShow {
			showCnt++
		} else {
			movieCnt++
		}
		for _, e := range g.entries {
			if rn := strings.TrimSpace(e.ev.RuleName); rn != "" {
				ruleSet[rn] = struct{}{}
			}
			if e.ev.CompletedAt.After(latest) {
				latest = e.ev.CompletedAt
			}
		}
	}

	// Single-item streamlined card.
	if len(allEvents) == 1 && len(groups) == 1 {
		g := groups[0]
		e := g.entries[0]
		icon := "🎬"
		if g.kind == MediaKindShow {
			icon = "📺"
		}
		fmt.Fprintf(&b, "<b>%s 上传并生成 STRM 完成</b>\n", icon)
		b.WriteString("━━━━━━━━━━━━━━━━\n")
		b.WriteString("<b>" + html.EscapeString(displayTitle(g.title, g.year)) + "</b>")
		if g.kind == MediaKindShow {
			if ep := formatEpisodeSummary([]ParsedMedia{e.parsed}); ep != "" {
				b.WriteString("  <code>" + html.EscapeString(ep) + "</code>")
			}
		}
		b.WriteString("\n")
		meta := []string{"📦 " + formatBytes(e.ev.Size)}
		if e.parsed.Resolution != "" {
			meta = append(meta, "<code>"+html.EscapeString(e.parsed.Resolution)+"</code>")
		}
		meta = append(meta, uploadModeLabel(e.ev.InstantHit))
		b.WriteString(strings.Join(meta, " · ") + "\n")
		writeRulesFooter(&b, ruleSet)
		var detailLines []string
		if e.ev.RemotePath != "" {
			detailLines = append(detailLines, "云端：<code>"+html.EscapeString(e.ev.RemotePath)+"</code>")
		}
		if e.ev.STRMPath != "" {
			detailLines = append(detailLines, "STRM：<code>"+html.EscapeString(e.ev.STRMPath)+"</code>")
		}
		if len(detailLines) > 0 {
			b.WriteString("<blockquote expandable>" + strings.Join(detailLines, "\n") + "</blockquote>\n")
		}
		writeTimestamp(&b, latest)
		return strings.TrimRight(b.String(), "\n")
	}

	// Single show with multiple episodes merged into one card.
	if len(groups) == 1 && groups[0].kind == MediaKindShow {
		g := groups[0]
		b.WriteString("<b>📺 上传并生成 STRM 完成</b>\n")
		b.WriteString("━━━━━━━━━━━━━━━━\n")
		b.WriteString("<b>" + html.EscapeString(displayTitle(g.title, g.year)) + "</b>\n")
		epSummary := formatEpisodeSummary(collectParsed(g.entries))
		b.WriteString(fmt.Sprintf("共 <b>%d</b> 集", len(g.entries)))
		if epSummary != "" {
			b.WriteString(" · <code>" + html.EscapeString(epSummary) + "</code>")
		}
		b.WriteString("\n")
		meta := []string{"📦 " + formatBytes(g.totalSize)}
		if commonRes := commonResolution(g.entries); commonRes != "" {
			meta = append(meta, "<code>"+html.EscapeString(commonRes)+"</code>")
		}
		meta = append(meta, uploadModeSummary(g.instantCnt, g.uploadCnt))
		b.WriteString(strings.Join(meta, " · ") + "\n")
		writeRulesFooter(&b, ruleSet)
		writeGroupDetails(&b, g, maxDetails)
		writeTimestamp(&b, latest)
		return strings.TrimRight(b.String(), "\n")
	}

	// Multi-item / multi-show merged notification.
	b.WriteString("<b>✅ 上传并生成 STRM 完成</b>\n")
	b.WriteString("━━━━━━━━━━━━━━━━\n")
	summaryParts := []string{fmt.Sprintf("共 <b>%d</b> 个文件", len(allEvents))}
	if showCnt > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("%d 部剧集", showCnt))
	}
	if movieCnt > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("%d 部电影", movieCnt))
	}
	summaryParts = append(summaryParts, "<b>"+formatBytes(totalSize)+"</b>")
	b.WriteString("📊 " + strings.Join(summaryParts, " · ") + "\n")

	for _, g := range groups {
		b.WriteString("\n")
		writeGroupBlock(&b, g, maxDetails)
	}

	b.WriteString("\n")
	writeRulesFooter(&b, ruleSet)
	writeTimestamp(&b, latest)
	return strings.TrimRight(b.String(), "\n")
}

func writeGroupBlock(b *strings.Builder, g *mediaGroup, maxDetails int) {
	icon := "🎬"
	if g.kind == MediaKindShow {
		icon = "📺"
	}
	fmt.Fprintf(b, "%s <b>%s</b>\n", icon, html.EscapeString(displayTitle(g.title, g.year)))

	if g.kind == MediaKindShow {
		epSummary := formatEpisodeSummary(collectParsed(g.entries))
		parts := make([]string, 0, 4)
		if len(g.entries) > 1 {
			parts = append(parts, fmt.Sprintf("<b>%d</b> 集", len(g.entries)))
		}
		if epSummary != "" {
			parts = append(parts, "<code>"+html.EscapeString(epSummary)+"</code>")
		}
		parts = append(parts, formatBytes(g.totalSize))
		if commonRes := commonResolution(g.entries); commonRes != "" && len(g.entries) == 1 {
			parts = append(parts, "<code>"+html.EscapeString(commonRes)+"</code>")
		}
		parts = append(parts, uploadModeSummary(g.instantCnt, g.uploadCnt))
		b.WriteString("└ " + strings.Join(parts, " · ") + "\n")
		if len(g.entries) > 1 && maxDetails > 0 {
			writeGroupDetails(b, g, maxDetails)
		}
		return
	}

	// Movie group (1 file or multiple versions of the same movie).
	parts := make([]string, 0, 4)
	if len(g.entries) > 1 {
		parts = append(parts, fmt.Sprintf("<b>%d</b> 个版本", len(g.entries)))
	}
	parts = append(parts, formatBytes(g.totalSize))
	if res := commonResolution(g.entries); res != "" && len(g.entries) == 1 {
		parts = append(parts, "<code>"+html.EscapeString(res)+"</code>")
	}
	parts = append(parts, uploadModeSummary(g.instantCnt, g.uploadCnt))
	b.WriteString("└ " + strings.Join(parts, " · ") + "\n")
	if len(g.entries) > 1 && maxDetails > 0 {
		writeGroupDetails(b, g, maxDetails)
	}
}

func writeGroupDetails(b *strings.Builder, g *mediaGroup, maxLines int) {
	if maxLines <= 0 || len(g.entries) == 0 {
		return
	}
	limit := min(len(g.entries), maxLines)
	lines := make([]string, 0, limit+1)
	for i := range limit {
		e := g.entries[i]
		parts := make([]string, 0, 4)
		if g.kind == MediaKindShow {
			if ep := formatEpisodeSummary([]ParsedMedia{e.parsed}); ep != "" {
				parts = append(parts, "<code>"+html.EscapeString(ep)+"</code>")
			} else {
				parts = append(parts, html.EscapeString(e.ev.FileName))
			}
		} else {
			if e.parsed.Resolution != "" {
				parts = append(parts, "<code>"+html.EscapeString(e.parsed.Resolution)+"</code>")
			} else {
				parts = append(parts, html.EscapeString(e.ev.FileName))
			}
		}
		parts = append(parts, formatBytes(e.ev.Size))
		if e.parsed.Resolution != "" && g.kind == MediaKindShow {
			parts = append(parts, "<code>"+html.EscapeString(e.parsed.Resolution)+"</code>")
		}
		parts = append(parts, uploadModeLabel(e.ev.InstantHit))
		lines = append(lines, "• "+strings.Join(parts, " · "))
	}
	if len(g.entries) > limit {
		lines = append(lines, fmt.Sprintf("… 其余 %d 项已省略", len(g.entries)-limit))
	}
	b.WriteString("<blockquote expandable>" + strings.Join(lines, "\n") + "</blockquote>\n")
}

func splitGroupsIntoMessages(allEvents []UploadSTRMEvent, groups []*mediaGroup) []string {
	var messages []string
	var cur []UploadSTRMEvent
	var curGroups []*mediaGroup

	flush := func() {
		if len(curGroups) == 0 {
			return
		}
		msg := renderBatch(cur, curGroups, 0)
		if utf16Len(msg) > telegramMaxMessageUnits {
			// Extreme edge case: single group header still too large, trim with runes.
			msg = truncateUTF16(msg, telegramMaxMessageUnits)
		}
		messages = append(messages, msg)
		cur = nil
		curGroups = nil
	}

	for _, g := range groups {
		evSlice := make([]UploadSTRMEvent, 0, len(g.entries))
		for _, e := range g.entries {
			evSlice = append(evSlice, e.ev)
		}
		if len(curGroups) > 0 {
			trialEvents := append(append([]UploadSTRMEvent(nil), cur...), evSlice...)
			trialGroups := append(append([]*mediaGroup(nil), curGroups...), g)
			if utf16Len(renderBatch(trialEvents, trialGroups, 0)) > telegramMaxMessageUnits {
				flush()
			}
		}
		cur = append(cur, evSlice...)
		curGroups = append(curGroups, g)
	}
	flush()
	if len(messages) > 1 {
		for i := range messages {
			messages[i] = fmt.Sprintf("<i>(%d/%d)</i>\n%s", i+1, len(messages), messages[i])
		}
	}
	return messages
}

func writeRulesFooter(b *strings.Builder, ruleSet map[string]struct{}) {
	if len(ruleSet) == 0 {
		return
	}
	names := make([]string, 0, len(ruleSet))
	for name := range ruleSet {
		names = append(names, "<code>"+html.EscapeString(name)+"</code>")
	}
	sort.Strings(names)
	b.WriteString("📁 规则：" + strings.Join(names, "、") + "\n")
}

func writeTimestamp(b *strings.Builder, ts time.Time) {
	if ts.IsZero() {
		ts = time.Now()
	}
	b.WriteString("<i>🕒 " + ts.Local().Format("2006-01-02 15:04:05") + "</i>")
}

func displayTitle(title, year string) string {
	if title == "" {
		return "未知媒体"
	}
	if year != "" {
		return title + " (" + year + ")"
	}
	return title
}

func collectParsed(entries []groupedEntry) []ParsedMedia {
	out := make([]ParsedMedia, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.parsed)
	}
	return out
}

func commonResolution(entries []groupedEntry) string {
	var res string
	for _, e := range entries {
		if e.parsed.Resolution == "" {
			continue
		}
		if res == "" {
			res = e.parsed.Resolution
		} else if res != e.parsed.Resolution {
			return ""
		}
	}
	return res
}

func uploadModeLabel(instant bool) string {
	if instant {
		return "⚡ 秒传"
	}
	return "⬆️ 上传"
}

func uploadModeSummary(instant, uploaded int) string {
	switch {
	case instant > 0 && uploaded == 0:
		return "⚡ 秒传"
	case uploaded > 0 && instant == 0:
		return "⬆️ 上传"
	default:
		return fmt.Sprintf("⚡ 秒传 %d / ⬆️ 上传 %d", instant, uploaded)
	}
}

func formatBytes(bytes int64) string {
	if bytes <= 0 {
		return "0 B"
	}
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	units := []string{"KB", "MB", "GB", "TB", "PB"}
	return fmt.Sprintf("%.1f %s", float64(bytes)/float64(div), units[exp])
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// truncateUTF16 trims HTML text to at most maxUnits UTF-16 code units without breaking tags
// or HTML entities, closing any still-open tags cleanly.
func truncateUTF16(s string, maxUnits int) string {
	if utf16Len(s) <= maxUnits {
		return s
	}
	var out strings.Builder
	var openTags []string
	units := 0
	const ellipsis = "…"

	closingCost := func() int {
		n := utf16Len(ellipsis)
		for _, tag := range openTags {
			n += len(tag) + 3
		}
		return n
	}

	i := 0
	for i < len(s) {
		if s[i] == '<' {
			end := strings.IndexByte(s[i:], '>')
			if end < 0 {
				break
			}
			tok := s[i : i+end+1]
			isClose := strings.HasPrefix(tok, "</")
			tagName := ""
			if isClose {
				tagName = strings.TrimSpace(tok[2 : len(tok)-1])
			} else if !strings.HasSuffix(tok, "/>") {
				inner := strings.TrimSpace(tok[1 : len(tok)-1])
				if sp := strings.IndexAny(inner, " \t\r\n"); sp >= 0 {
					tagName = inner[:sp]
				} else {
					tagName = inner
				}
			}
			tokUnits := utf16Len(tok)
			if isClose {
				out.WriteString(tok)
				units += tokUnits
				if len(openTags) > 0 && strings.EqualFold(openTags[len(openTags)-1], tagName) {
					openTags = openTags[:len(openTags)-1]
				}
				i += end + 1
				continue
			}
			extraClose := 0
			if tagName != "" {
				extraClose = len(tagName) + 3
			}
			if units+tokUnits+closingCost()+extraClose > maxUnits {
				break
			}
			out.WriteString(tok)
			units += tokUnits
			if tagName != "" {
				openTags = append(openTags, tagName)
			}
			i += end + 1
			continue
		}
		if s[i] == '&' {
			if semi := strings.IndexByte(s[i:], ';'); semi > 0 && semi <= 12 {
				ent := s[i : i+semi+1]
				entUnits := utf16Len(ent)
				if units+entUnits+closingCost() > maxUnits {
					break
				}
				out.WriteString(ent)
				units += entUnits
				i += semi + 1
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		ru := utf16.RuneLen(r)
		if units+ru+closingCost() > maxUnits {
			break
		}
		out.WriteRune(r)
		units += ru
		i += size
	}
	out.WriteString(ellipsis)
	for j := len(openTags) - 1; j >= 0; j-- {
		out.WriteString("</")
		out.WriteString(openTags[j])
		out.WriteByte('>')
	}
	return out.String()
}
