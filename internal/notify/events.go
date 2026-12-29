package notify

import (
	"fmt"
	"html"
	"path"
	"sort"
	"strings"
	"time"
)

const (
	maxAlertDetailLines = 20
	maxErrorRunes       = 240
)

// UploadFailureEvent describes a failed 115 upload job.
type UploadFailureEvent struct {
	FileName   string
	LocalPath  string
	RemotePath string
	RuleName   string
	Error      string
	OccurredAt time.Time
}

// UploadLinkageFailureEvent describes a post-upload linkage step failure (STRM generation or DeleteLocal).
type UploadLinkageFailureEvent struct {
	FileName   string
	RemotePath string
	RuleName   string
	Stage      string // "strm" | "delete_local"
	Error      string
	OccurredAt time.Time
}

// EmbyDeleteItem represents one cloud file or directory targeted by an Emby deletion webhook.
type EmbyDeleteItem struct {
	Path     string
	ItemType string
	Error    string
}

// EmbyDeleteEvent summarizes actionable results of an Emby deletion webhook (deleted and/or failed).
type EmbyDeleteEvent struct {
	EventName    string
	Deleted      []EmbyDeleteItem
	Failed       []EmbyDeleteItem
	IndexDeleted int
	OccurredAt   time.Time
}

// LifeSyncItem represents one actionable 115 life-event linkage item.
type LifeSyncItem struct {
	Action string // "新增" | "更新" | "重命名" | "移动" | "删除" | "移出清理" | "失败"
	Path   string
	Detail string
	Error  string
}

// LifeSyncEvent summarizes an incremental 115 life-event sync that caused real local/Emby changes or failures.
type LifeSyncEvent struct {
	Created         int
	Updated         int
	Deleted         int
	Failed          int
	Items           []LifeSyncItem
	EmbyDirs        []string
	EmbyRefreshMode string
	OccurredAt      time.Time
}

// HasActionableContent reports whether a LifeSyncEvent contains real changes or failures worth notifying.
func (e LifeSyncEvent) HasActionableContent() bool {
	return e.Created > 0 || e.Updated > 0 || e.Deleted > 0 || e.Failed > 0 || len(e.Items) > 0
}

// AccountAuthAlertEvent reports a 115 credential transitioning to invalid.
type AccountAuthAlertEvent struct {
	AccountID   int64
	AccountName string
	Credential  string // "Cookie" | "Open API" | "115 凭据"
	Reason      string
	OccurredAt  time.Time
}

func shortenText(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "..."
}

func itemDisplayName(remotePath, fileName string) string {
	if strings.TrimSpace(fileName) != "" {
		return strings.TrimSpace(fileName)
	}
	if strings.TrimSpace(remotePath) != "" {
		base := path.Base(strings.ReplaceAll(strings.TrimSpace(remotePath), "\\", "/"))
		if base != "" && base != "/" && base != "." {
			return base
		}
		return strings.TrimSpace(remotePath)
	}
	return "未知文件"
}

func splitRenderedBlocks(header string, lines []string, footer string) []string {
	var out []string
	var b strings.Builder
	b.WriteString(header)
	count := 0
	for _, line := range lines {
		candidate := line + "\n"
		if count > 0 && utf16Len(b.String())+utf16Len(candidate)+utf16Len(footer) > telegramMaxMessageUnits {
			if footer != "" {
				b.WriteString(footer)
			}
			out = append(out, strings.TrimSpace(b.String()))
			b.Reset()
			b.WriteString(header)
			count = 0
		}
		b.WriteString(candidate)
		count++
	}
	if count > 0 || len(lines) == 0 {
		if footer != "" {
			b.WriteString(footer)
		}
		out = append(out, strings.TrimSpace(b.String()))
	}
	return out
}

// FormatUploadFailureMessages renders batched 115 upload failure notifications.
func FormatUploadFailureMessages(events []UploadFailureEvent) []string {
	if len(events) == 0 {
		return nil
	}
	latest := events[len(events)-1].OccurredAt
	header := fmt.Sprintf("<b>❌ 115 上传失败</b> · <b>%d 个文件</b>\n\n", len(events))
	lines := make([]string, 0, len(events))
	shown := events
	extra := 0
	if len(events) > maxAlertDetailLines {
		shown = events[:maxAlertDetailLines]
		extra = len(events) - maxAlertDetailLines
	}
	for _, ev := range shown {
		name := html.EscapeString(itemDisplayName(ev.RemotePath, ev.FileName))
		errMsg := html.EscapeString(shortenText(ev.Error, maxErrorRunes))
		line := fmt.Sprintf("• <b>%s</b>", name)
		if ev.RuleName != "" {
			line += fmt.Sprintf(" (<code>%s</code>)", html.EscapeString(ev.RuleName))
		}
		if errMsg != "" {
			line += fmt.Sprintf("\n  └ <code>%s</code>", errMsg)
		}
		lines = append(lines, line)
	}
	if extra > 0 {
		lines = append(lines, fmt.Sprintf("• <i>… 其余 %d 个失败任务请前往记录中心查看</i>", extra))
	}
	var fb strings.Builder
	fb.WriteString("\n")
	writeTimestamp(&fb, latest)
	return splitRenderedBlocks(header, lines, fb.String())
}

// FormatUploadLinkageFailureMessages renders post-upload linkage failures (STRM / DeleteLocal).
func FormatUploadLinkageFailureMessages(events []UploadLinkageFailureEvent) []string {
	if len(events) == 0 {
		return nil
	}
	latest := events[len(events)-1].OccurredAt
	header := fmt.Sprintf("<b>⚠️ 上传完成但联动失败</b> · <b>%d 项</b>\n\n", len(events))
	lines := make([]string, 0, len(events))
	shown := events
	extra := 0
	if len(events) > maxAlertDetailLines {
		shown = events[:maxAlertDetailLines]
		extra = len(events) - maxAlertDetailLines
	}
	for _, ev := range shown {
		stage := "联动处理"
		switch ev.Stage {
		case "strm":
			stage = "生成 STRM"
		case "subtitle":
			stage = "保存字幕"
		case "delete_local":
			stage = "删除本地文件"
		}
		name := html.EscapeString(itemDisplayName(ev.RemotePath, ev.FileName))
		errMsg := html.EscapeString(shortenText(ev.Error, maxErrorRunes))
		line := fmt.Sprintf("• [%s] <b>%s</b>", stage, name)
		if errMsg != "" {
			line += fmt.Sprintf("\n  └ <code>%s</code>", errMsg)
		}
		lines = append(lines, line)
	}
	if extra > 0 {
		lines = append(lines, fmt.Sprintf("• <i>… 其余 %d 项请查看日志</i>", extra))
	}
	var fb strings.Builder
	fb.WriteString("\n")
	writeTimestamp(&fb, latest)
	return splitRenderedBlocks(header, lines, fb.String())
}

// FormatEmbyDeleteMessages renders batched Emby-to-115 deletion linkage results.
func FormatEmbyDeleteMessages(events []EmbyDeleteEvent) []string {
	if len(events) == 0 {
		return nil
	}
	var deleted, failed []EmbyDeleteItem
	indexDeleted := 0
	var latest time.Time
	for _, ev := range events {
		deleted = append(deleted, ev.Deleted...)
		failed = append(failed, ev.Failed...)
		indexDeleted += ev.IndexDeleted
		if ev.OccurredAt.After(latest) {
			latest = ev.OccurredAt
		}
	}
	if len(deleted) == 0 && len(failed) == 0 {
		return nil
	}

	title := "<b>🗑 Emby 删除联动</b>"
	if len(failed) > 0 && len(deleted) == 0 {
		title = "<b>❌ Emby 删除联动失败</b>"
	} else if len(failed) > 0 {
		title = "<b>⚠️ Emby 删除联动（部分失败）</b>"
	}
	var stats []string
	if len(deleted) > 0 {
		stats = append(stats, fmt.Sprintf("已删云盘 %d 项", len(deleted)))
	}
	if len(failed) > 0 {
		stats = append(stats, fmt.Sprintf("失败 %d 项", len(failed)))
	}
	if indexDeleted > 0 {
		stats = append(stats, fmt.Sprintf("清理索引 %d 条", indexDeleted))
	}
	header := fmt.Sprintf("%s · <b>%s</b>\n\n", title, strings.Join(stats, " / "))

	var lines []string
	appendItems := func(prefix string, items []EmbyDeleteItem, withErr bool) {
		limit := len(items)
		if limit > maxAlertDetailLines {
			limit = maxAlertDetailLines
		}
		for _, it := range items[:limit] {
			label := html.EscapeString(shortenText(it.Path, 160))
			if it.ItemType != "" {
				label = fmt.Sprintf("<code>%s</code> %s", html.EscapeString(it.ItemType), label)
			}
			line := fmt.Sprintf("%s %s", prefix, label)
			if withErr && strings.TrimSpace(it.Error) != "" {
				line += fmt.Sprintf("\n  └ <code>%s</code>", html.EscapeString(shortenText(it.Error, maxErrorRunes)))
			}
			lines = append(lines, line)
		}
		if len(items) > limit {
			lines = append(lines, fmt.Sprintf("• <i>… 其余 %d 项省略</i>", len(items)-limit))
		}
	}
	if len(deleted) > 0 {
		appendItems("✅", deleted, false)
	}
	if len(failed) > 0 {
		appendItems("❌", failed, true)
	}

	var fb strings.Builder
	fb.WriteString("\n")
	writeTimestamp(&fb, latest)
	return splitRenderedBlocks(header, lines, fb.String())
}

func lifeSyncActionIcon(action string) string {
	switch action {
	case "新增":
		return "➕"
	case "更新", "重命名", "移动":
		return "✏️"
	case "删除", "移出清理":
		return "🗑"
	case "失败":
		return "❌"
	default:
		return "•"
	}
}

func lifeSyncActionOrder(action string) int {
	switch action {
	case "新增":
		return 0
	case "更新":
		return 1
	case "重命名":
		return 2
	case "移动":
		return 3
	case "删除":
		return 4
	case "移出清理":
		return 5
	case "失败":
		return 6
	default:
		return 7
	}
}

func normalizeLifeSyncPath(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	if p == "" {
		return ""
	}
	if strings.Contains(p, "/") && !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

type lifeSyncEntry struct {
	item   LifeSyncItem
	path   string
	parsed ParsedMedia
}

type lifeSyncGroup struct {
	action  string
	kind    MediaKind
	key     string
	title   string
	year    string
	dir     string
	entries []lifeSyncEntry
}

func buildLifeSyncGroups(items []LifeSyncItem) (grouped []*lifeSyncGroup, standalone []lifeSyncEntry) {
	byKey := make(map[string]*lifeSyncGroup)
	var groupKeys []string

	for _, it := range items {
		norm := normalizeLifeSyncPath(it.Path)
		base := ""
		if norm != "" {
			base = path.Base(norm)
		}
		parsed := ParseMediaInfo(norm, base)
		entry := lifeSyncEntry{item: it, path: norm, parsed: parsed}

		// Items with errors or extra details stay standalone so their context is never hidden.
		if strings.TrimSpace(it.Error) != "" || strings.TrimSpace(it.Detail) != "" || norm == "" {
			standalone = append(standalone, entry)
			continue
		}

		gk := it.Action + "|" + parsed.GroupKey
		g, ok := byKey[gk]
		if !ok {
			dir := path.Dir(norm)
			if dir == "." || dir == "/" {
				dir = ""
			}
			g = &lifeSyncGroup{
				action: it.Action,
				kind:   parsed.Kind,
				key:    gk,
				title:  parsed.Title,
				year:   parsed.Year,
				dir:    dir,
			}
			byKey[gk] = g
			groupKeys = append(groupKeys, gk)
		} else {
			if g.year == "" && parsed.Year != "" {
				g.year = parsed.Year
			}
			if g.title == "" && parsed.Title != "" {
				g.title = parsed.Title
			}
			dir := path.Dir(norm)
			if dir == "." || dir == "/" {
				dir = ""
			}
			if g.dir != dir {
				g.dir = ""
			}
		}
		g.entries = append(g.entries, entry)
	}

	grouped = make([]*lifeSyncGroup, 0, len(groupKeys))
	for _, k := range groupKeys {
		g := byKey[k]
		if len(g.entries) < 2 && !isSingleEpisodeGroup(g) {
			standalone = append(standalone, g.entries[0])
			continue
		}
		sortLifeSyncEntries(g.entries, g.kind)
		grouped = append(grouped, g)
	}

	sort.SliceStable(grouped, func(i, j int) bool {
		ai, aj := lifeSyncActionOrder(grouped[i].action), lifeSyncActionOrder(grouped[j].action)
		if ai != aj {
			return ai < aj
		}
		return displayTitle(grouped[i].title, grouped[i].year) < displayTitle(grouped[j].title, grouped[j].year)
	})
	sort.SliceStable(standalone, func(i, j int) bool {
		ai, aj := lifeSyncActionOrder(standalone[i].item.Action), lifeSyncActionOrder(standalone[j].item.Action)
		if ai != aj {
			return ai < aj
		}
		if standalone[i].parsed.GroupKey == standalone[j].parsed.GroupKey && standalone[i].parsed.Kind == MediaKindShow {
			return compareParsedMedia(standalone[i].parsed, standalone[j].parsed, standalone[i].path, standalone[j].path)
		}
		return standalone[i].path < standalone[j].path
	})
	return grouped, standalone
}

func isSingleEpisodeGroup(g *lifeSyncGroup) bool {
	if g == nil || len(g.entries) != 1 || g.kind != MediaKindShow {
		return false
	}
	p := g.entries[0].parsed
	return strings.TrimSpace(p.Title) != "" && p.HasSeason && p.HasEpisode
}

func sortLifeSyncEntries(entries []lifeSyncEntry, kind MediaKind) {
	sort.SliceStable(entries, func(i, j int) bool {
		if kind == MediaKindShow {
			return compareParsedMedia(entries[i].parsed, entries[j].parsed, entries[i].path, entries[j].path)
		}
		return entries[i].path < entries[j].path
	})
}

func compareParsedMedia(a, b ParsedMedia, pathA, pathB string) bool {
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
	return pathA < pathB
}

func renderLifeSyncMessage(stats []string, grouped []*lifeSyncGroup, standalone []lifeSyncEntry, embyMode string, embyDirCount int, latest time.Time, maxDetails int) string {
	var b strings.Builder
	b.WriteString("<b>🔄 115 生活事件联动</b>")
	if len(stats) > 0 {
		b.WriteString(" · <b>" + strings.Join(stats, " / ") + "</b>")
	}
	b.WriteString("\n━━━━━━━━━━━━━━━━\n")

	for _, g := range grouped {
		icon := lifeSyncActionIcon(g.action)
		fmt.Fprintf(&b, "%s [%s] <b>%s</b>\n", icon, html.EscapeString(g.action), html.EscapeString(displayTitle(g.title, g.year)))

		var meta []string
		if g.kind == MediaKindShow {
			parsedList := make([]ParsedMedia, 0, len(g.entries))
			for _, e := range g.entries {
				parsedList = append(parsedList, e.parsed)
			}
			meta = append(meta, fmt.Sprintf("<b>%d</b> 集", len(g.entries)))
			if epSummary := formatEpisodeSummary(parsedList); epSummary != "" {
				meta = append(meta, "<code>"+html.EscapeString(epSummary)+"</code>")
			}
		} else {
			meta = append(meta, fmt.Sprintf("<b>%d</b> 项", len(g.entries)))
		}
		if res := commonLifeSyncResolution(g.entries); res != "" {
			meta = append(meta, "<code>"+html.EscapeString(res)+"</code>")
		}
		b.WriteString("└ " + strings.Join(meta, " · ") + "\n")

		if maxDetails > 0 {
			limit := min(len(g.entries), maxDetails)
			detailLines := make([]string, 0, limit+2)
			if g.dir != "" {
				detailLines = append(detailLines, "目录：<code>"+html.EscapeString(shortenText(g.dir, 160))+"</code>")
			}
			for _, e := range g.entries[:limit] {
				var parts []string
				if g.kind == MediaKindShow {
					if ep := formatEpisodeSummary([]ParsedMedia{e.parsed}); ep != "" {
						parts = append(parts, "<code>"+html.EscapeString(ep)+"</code>")
					} else {
						parts = append(parts, "<code>"+html.EscapeString(shortenText(path.Base(e.path), 120))+"</code>")
					}
					if e.parsed.Resolution != "" {
						parts = append(parts, "<code>"+html.EscapeString(e.parsed.Resolution)+"</code>")
					}
				} else {
					parts = append(parts, "<code>"+html.EscapeString(shortenText(path.Base(e.path), 120))+"</code>")
					if e.parsed.Resolution != "" {
						parts = append(parts, "<code>"+html.EscapeString(e.parsed.Resolution)+"</code>")
					}
				}
				detailLines = append(detailLines, "• "+strings.Join(parts, " · "))
			}
			if len(g.entries) > limit {
				detailLines = append(detailLines, fmt.Sprintf("… 其余 %d 项已省略", len(g.entries)-limit))
			}
			b.WriteString("<blockquote expandable>" + strings.Join(detailLines, "\n") + "</blockquote>\n")
		}
	}

	limit := min(len(standalone), maxAlertDetailLines)
	for _, e := range standalone[:limit] {
		it := e.item
		icon := lifeSyncActionIcon(it.Action)
		label := "未知路径"
		if e.path != "" {
			label = "<code>" + html.EscapeString(shortenText(e.path, 160)) + "</code>"
		}
		fmt.Fprintf(&b, "%s [%s] %s\n", icon, html.EscapeString(it.Action), label)
		if strings.TrimSpace(it.Error) != "" {
			fmt.Fprintf(&b, "  └ <code>%s</code>\n", html.EscapeString(shortenText(it.Error, maxErrorRunes)))
		} else if strings.TrimSpace(it.Detail) != "" {
			fmt.Fprintf(&b, "  └ <i>%s</i>\n", html.EscapeString(shortenText(it.Detail, 120)))
		}
	}
	if len(standalone) > limit {
		fmt.Fprintf(&b, "• <i>… 其余 %d 项省略</i>\n", len(standalone)-limit)
	}

	if embyMode != "" {
		modeLabel := embyMode
		switch embyMode {
		case "targeted":
			modeLabel = "定向刷新"
		case "full":
			modeLabel = "全库刷新"
		case "failed":
			modeLabel = "刷新失败"
		}
		fmt.Fprintf(&b, "\n🎬 Emby 联动：%s", html.EscapeString(modeLabel))
		if embyDirCount > 0 {
			fmt.Fprintf(&b, "（%d 个目录）", embyDirCount)
		}
		b.WriteString("\n")
	}
	b.WriteString("\n")
	writeTimestamp(&b, latest)
	return strings.TrimSpace(b.String())
}

func commonLifeSyncResolution(entries []lifeSyncEntry) string {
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

// FormatLifeSyncMessage merges batched incremental 115 life-event summaries into one message.
// Returns "" if there are no actionable changes or failures.
func FormatLifeSyncMessage(events []LifeSyncEvent) string {
	var created, updated, deleted, failed int
	var items []LifeSyncItem
	embyDirSet := make(map[string]struct{})
	embyMode := ""
	var latest time.Time

	for _, ev := range events {
		if !ev.HasActionableContent() {
			continue
		}
		created += ev.Created
		updated += ev.Updated
		deleted += ev.Deleted
		failed += ev.Failed
		items = append(items, ev.Items...)
		for _, d := range ev.EmbyDirs {
			if strings.TrimSpace(d) != "" {
				embyDirSet[strings.TrimSpace(d)] = struct{}{}
			}
		}
		if ev.EmbyRefreshMode != "" {
			embyMode = ev.EmbyRefreshMode
		}
		if ev.OccurredAt.After(latest) {
			latest = ev.OccurredAt
		}
	}
	if created == 0 && updated == 0 && deleted == 0 && failed == 0 && len(items) == 0 {
		return ""
	}

	var stats []string
	if created > 0 {
		stats = append(stats, fmt.Sprintf("新增 %d", created))
	}
	if updated > 0 {
		stats = append(stats, fmt.Sprintf("更新 %d", updated))
	}
	if deleted > 0 {
		stats = append(stats, fmt.Sprintf("删除 %d", deleted))
	}
	if failed > 0 {
		stats = append(stats, fmt.Sprintf("失败 %d", failed))
	}

	grouped, standalone := buildLifeSyncGroups(items)
	for _, maxDetails := range []int{maxDetailLinesPerGroup, compactDetailLines, 0} {
		msg := renderLifeSyncMessage(stats, grouped, standalone, embyMode, len(embyDirSet), latest, maxDetails)
		if utf16Len(msg) <= telegramMaxMessageUnits {
			return msg
		}
	}
	return truncateUTF16(renderLifeSyncMessage(stats, grouped, standalone, embyMode, len(embyDirSet), latest, 0), telegramMaxMessageUnits)
}

// FormatAccountAuthAlertMessage renders a 115 credential invalidation alert.
func FormatAccountAuthAlertMessage(ev AccountAuthAlertEvent) string {
	acct := strings.TrimSpace(ev.AccountName)
	if acct == "" {
		if ev.AccountID > 0 {
			acct = fmt.Sprintf("账号 #%d", ev.AccountID)
		} else {
			acct = "115 主账号"
		}
	}
	cred := strings.TrimSpace(ev.Credential)
	if cred == "" {
		cred = "115 凭据"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<b>⚠️ 115 %s 失效告警</b>\n\n", html.EscapeString(cred))
	fmt.Fprintf(&b, "👤 账号：<b>%s</b>\n", html.EscapeString(acct))
	if strings.TrimSpace(ev.Reason) != "" {
		fmt.Fprintf(&b, "📝 原因：<code>%s</code>\n", html.EscapeString(shortenText(ev.Reason, maxErrorRunes)))
	}
	b.WriteString("💡 请前往账号管理页面重新扫码授权或更新凭据。\n\n")
	writeTimestamp(&b, ev.OccurredAt)
	return truncateUTF16(strings.TrimSpace(b.String()), telegramMaxMessageUnits)
}
