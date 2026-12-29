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
	telegramRichMaxUnits   = 32000 // Safe headroom under Bot API 10.1's 32,768 limit.
	maxRichDetailRows      = 25
	maxRichSummaryItemRows = 12
)

func richTable(rows ...string) string {
	var b strings.Builder
	b.WriteString("<table bordered striped compact>")
	for _, r := range rows {
		if r != "" {
			b.WriteString(r)
		}
	}
	b.WriteString("</table>")
	return b.String()
}

func richHeaderRow(headers ...string) string {
	var b strings.Builder
	b.WriteString("<tr>")
	for _, h := range headers {
		b.WriteString("<th>" + h + "</th>")
	}
	b.WriteString("</tr>")
	return b.String()
}

func richRow(cells ...string) string {
	var b strings.Builder
	b.WriteString("<tr>")
	for _, c := range cells {
		b.WriteString("<td>" + c + "</td>")
	}
	b.WriteString("</tr>")
	return b.String()
}

func richKVRow(k1, v1, k2, v2 string) string {
	return "<tr><td>" + k1 + "</td><td><b>" + v1 + "</b></td><td>" + k2 + "</td><td><b>" + v2 + "</b></td></tr>"
}

func richSpanRow(k, v string) string {
	return "<tr><td>" + k + "</td><td colspan=\"3\">" + v + "</td></tr>"
}

func richDetails(summary, body string) string {
	return "<details><summary>" + html.EscapeString(summary) + "</summary>" + body + "</details>"
}

func richTime(ts time.Time) string {
	if ts.IsZero() {
		ts = time.Now()
	}
	return ts.Local().Format("2006-01-02 15:04:05")
}

func commonGroupCategory(g *mediaGroup) string {
	var cat string
	for _, e := range g.entries {
		c := strings.TrimSpace(e.parsed.Category)
		if c == "" {
			continue
		}
		if cat == "" {
			cat = c
		} else if cat != c {
			return defaultKindCategory(g.kind)
		}
	}
	if cat != "" {
		return cat
	}
	return defaultKindCategory(g.kind)
}

func defaultKindCategory(kind MediaKind) string {
	if kind == MediaKindShow {
		return "剧集"
	}
	return "电影"
}

func commonQuality(entries []groupedEntry) string {
	var q string
	for _, e := range entries {
		v := strings.TrimSpace(e.parsed.Quality)
		if v == "" {
			v = strings.TrimSpace(e.parsed.Resolution)
		}
		if v == "" {
			continue
		}
		if q == "" {
			q = v
		} else if q != v {
			return commonResolution(entries)
		}
	}
	return q
}

func commonReleaseGroup(entries []groupedEntry) string {
	var g string
	for _, e := range entries {
		v := strings.TrimSpace(e.parsed.ReleaseGroup)
		if v == "" {
			continue
		}
		if g == "" {
			g = v
		} else if g != v {
			return ""
		}
	}
	return g
}

func joinRulesText(ruleSet map[string]struct{}) string {
	if len(ruleSet) == 0 {
		return ""
	}
	names := make([]string, 0, len(ruleSet))
	for name := range ruleSet {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, "、")
}

func compactUploadModeSummary(instant, uploaded int) string {
	switch {
	case instant > 0 && uploaded == 0:
		if instant == 1 {
			return "秒传"
		}
		return fmt.Sprintf("%d 秒传", instant)
	case uploaded > 0 && instant == 0:
		if uploaded == 1 {
			return "上传"
		}
		return fmt.Sprintf("%d 上传", uploaded)
	default:
		return fmt.Sprintf("%d 秒传 / %d 上传", instant, uploaded)
	}
}

// FormatUploadSTRMRichMessages renders upload+STRM completion notifications using Telegram
// Bot API 10.1+ Rich Message tables and collapsible <details> blocks.
func FormatUploadSTRMRichMessages(events []UploadSTRMEvent) []string {
	if len(events) == 0 {
		return nil
	}
	deduped := dedupeEvents(events)
	groups := buildGroups(deduped)
	msg := renderUploadSTRMRich(deduped, groups)
	if utf16Len(msg) <= telegramRichMaxUnits {
		return []string{msg}
	}
	return splitUploadSTRMRich(deduped, groups)
}

func renderUploadSTRMRich(allEvents []UploadSTRMEvent, groups []*mediaGroup) string {
	var totalSize int64
	var showCnt, movieCnt, instantCnt, uploadCnt int
	var latest time.Time
	ruleSet := make(map[string]struct{})
	for _, g := range groups {
		totalSize += g.totalSize
		instantCnt += g.instantCnt
		uploadCnt += g.uploadCnt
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
	rulesText := joinRulesText(ruleSet)

	// Single item (movie or single episode) -> compact MoviePilot-style card table.
	if len(allEvents) == 1 && len(groups) == 1 {
		g := groups[0]
		e := g.entries[0]
		icon := "🎬"
		if g.kind == MediaKindShow {
			icon = "📺"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "<b>%s %s</b> · 已入库 1 个文件\n\n", icon, html.EscapeString(displayTitle(g.title, g.year)))

		var rows []string
		rows = append(rows, richKVRow("类别", html.EscapeString(commonGroupCategory(g)), "大小", formatBytes(e.ev.Size)))
		relGrp := strings.TrimSpace(e.parsed.ReleaseGroup)
		if g.kind == MediaKindShow {
			ep := formatEpisodeSummary([]ParsedMedia{e.parsed})
			if ep == "" {
				ep = "-"
			}
			if relGrp != "" {
				rows = append(rows, richKVRow("集数", html.EscapeString(ep), "小组", html.EscapeString(relGrp)))
			} else {
				rows = append(rows, richKVRow("集数", html.EscapeString(ep), "方式", html.EscapeString(compactUploadModeSummary(g.instantCnt, g.uploadCnt))))
			}
		} else if relGrp != "" {
			rows = append(rows, richKVRow("小组", html.EscapeString(relGrp), "方式", html.EscapeString(compactUploadModeSummary(g.instantCnt, g.uploadCnt))))
		}
		if rulesText != "" && (g.kind != MediaKindShow || relGrp != "") {
			rows = append(rows, richKVRow("规则", html.EscapeString(rulesText), "方式", html.EscapeString(compactUploadModeSummary(g.instantCnt, g.uploadCnt))))
		} else if rulesText != "" {
			rows = append(rows, richSpanRow("规则", "<b>"+html.EscapeString(rulesText)+"</b>"))
		} else if g.kind != MediaKindShow && relGrp == "" {
			rows = append(rows, richSpanRow("方式", "<b>"+html.EscapeString(compactUploadModeSummary(g.instantCnt, g.uploadCnt))+"</b>"))
		}
		if q := commonQuality(g.entries); q != "" {
			rows = append(rows, richSpanRow("质量", "<code>"+html.EscapeString(q)+"</code>"))
		}
		rows = append(rows, richSpanRow("时间", "<code>"+richTime(latest)+"</code>"))
		b.WriteString(richTable(rows...))

		var pathRows []string
		if e.ev.FileName != "" {
			pathRows = append(pathRows, richRow("名称", "<code>"+html.EscapeString(shortenText(e.ev.FileName, 180))+"</code>"))
		}
		if e.ev.RemotePath != "" {
			pathRows = append(pathRows, richRow("云端", "<code>"+html.EscapeString(shortenText(e.ev.RemotePath, 180))+"</code>"))
		}
		if e.ev.STRMPath != "" {
			pathRows = append(pathRows, richRow("STRM", "<code>"+html.EscapeString(shortenText(e.ev.STRMPath, 180))+"</code>"))
		}
		if len(pathRows) > 0 {
			b.WriteString("\n" + richDetails("查看文件与路径", richTable(pathRows...)))
		}
		return b.String()
	}

	// Single show with multiple episodes -> compact table + collapsed episode details table.
	if len(groups) == 1 && groups[0].kind == MediaKindShow {
		g := groups[0]
		epSummary := formatEpisodeSummary(collectParsed(g.entries))
		if epSummary == "" {
			epSummary = fmt.Sprintf("%d 集", len(g.entries))
		}
		var b strings.Builder
		fmt.Fprintf(&b, "<b>📺 %s</b> · 已入库 %d 集\n\n", html.EscapeString(displayTitle(g.title, g.year)), len(g.entries))

		var rows []string
		rows = append(rows, richKVRow("类别", html.EscapeString(commonGroupCategory(g)), "大小", formatBytes(g.totalSize)))
		if relGrp := commonReleaseGroup(g.entries); relGrp != "" {
			rows = append(rows, richKVRow("集数", html.EscapeString(epSummary), "小组", html.EscapeString(relGrp)))
			if rulesText != "" {
				rows = append(rows, richKVRow("规则", html.EscapeString(rulesText), "方式", html.EscapeString(compactUploadModeSummary(g.instantCnt, g.uploadCnt))))
			} else {
				rows = append(rows, richSpanRow("方式", "<b>"+html.EscapeString(compactUploadModeSummary(g.instantCnt, g.uploadCnt))+"</b>"))
			}
		} else {
			rows = append(rows, richKVRow("集数", html.EscapeString(epSummary), "方式", html.EscapeString(compactUploadModeSummary(g.instantCnt, g.uploadCnt))))
			if rulesText != "" {
				rows = append(rows, richSpanRow("规则", "<b>"+html.EscapeString(rulesText)+"</b>"))
			}
		}
		if q := commonQuality(g.entries); q != "" {
			rows = append(rows, richSpanRow("质量", "<code>"+html.EscapeString(q)+"</code>"))
		}
		rows = append(rows, richSpanRow("时间", "<code>"+richTime(latest)+"</code>"))
		b.WriteString(richTable(rows...))

		if det := renderShowEpisodeDetailsRich(g); det != "" {
			b.WriteString("\n" + det)
		}
		return b.String()
	}

	// Multiple shows / movies merged -> single compact summary table + one row per title.
	var b strings.Builder
	fmt.Fprintf(&b, "<b>✅ 上传并生成 STRM 完成</b> · 已入库 %d 个文件\n\n", len(allEvents))

	var metaParts []string
	if showCnt > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d 部剧集", showCnt))
	}
	if movieCnt > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d 部电影", movieCnt))
	}
	var sumRows []string
	sumRows = append(sumRows, richKVRow("内容", html.EscapeString(strings.Join(metaParts, " / ")), "大小", formatBytes(totalSize)))
	if rulesText != "" {
		sumRows = append(sumRows, richKVRow("规则", html.EscapeString(rulesText), "方式", html.EscapeString(compactUploadModeSummary(instantCnt, uploadCnt))))
	} else {
		sumRows = append(sumRows, richSpanRow("方式", "<b>"+html.EscapeString(compactUploadModeSummary(instantCnt, uploadCnt))+"</b>"))
	}
	sumRows = append(sumRows, richSpanRow("时间", "<code>"+richTime(latest)+"</code>"))
	b.WriteString(richTable(sumRows...))

	itemRows := make([]string, 0, len(groups)+2)
	itemRows = append(itemRows, richHeaderRow("媒体", "范围", "大小", "方式"))
	limit := min(len(groups), maxRichSummaryItemRows)
	for _, g := range groups[:limit] {
		rangeText := "1 部"
		if g.kind == MediaKindShow {
			if ep := formatEpisodeSummary(collectParsed(g.entries)); ep != "" {
				rangeText = ep
			} else {
				rangeText = fmt.Sprintf("%d 集", len(g.entries))
			}
		} else if len(g.entries) > 1 {
			rangeText = fmt.Sprintf("%d 版本", len(g.entries))
		}
		itemRows = append(itemRows, richRow(
			html.EscapeString(shortenText(displayTitle(g.title, g.year), 42)),
			"<code>"+html.EscapeString(rangeText)+"</code>",
			formatBytes(g.totalSize),
			html.EscapeString(compactUploadModeSummary(g.instantCnt, g.uploadCnt)),
		))
	}
	if len(groups) > limit {
		itemRows = append(itemRows, fmt.Sprintf("<tr><td colspan=\"4\"><i>… 其余 %d 部媒体已省略</i></td></tr>", len(groups)-limit))
	}
	b.WriteString("\n" + richTable(itemRows...))

	var detailSections []string
	for _, g := range groups[:limit] {
		if len(g.entries) <= 1 {
			continue
		}
		var rows []string
		rows = append(rows, richHeaderRow("分集/版本", "大小", "方式"))
		epLimit := min(len(g.entries), maxRichDetailRows)
		for _, e := range g.entries[:epLimit] {
			label := e.ev.FileName
			if g.kind == MediaKindShow {
				if ep := formatEpisodeSummary([]ParsedMedia{e.parsed}); ep != "" {
					label = ep
				}
			} else if e.parsed.Resolution != "" {
				label = e.parsed.Resolution
			}
			rows = append(rows, richRow("<code>"+html.EscapeString(shortenText(label, 60))+"</code>", formatBytes(e.ev.Size), html.EscapeString(compactUploadModeSummary(boolToInt(e.ev.InstantHit), boolToInt(!e.ev.InstantHit)))))
		}
		if len(g.entries) > epLimit {
			rows = append(rows, fmt.Sprintf("<tr><td colspan=\"3\"><i>… 其余 %d 项已省略</i></td></tr>", len(g.entries)-epLimit))
		}
		detailSections = append(detailSections, "<b>"+html.EscapeString(displayTitle(g.title, g.year))+"</b>"+richTable(rows...))
	}
	if len(detailSections) > 0 {
		b.WriteString("\n" + richDetails(fmt.Sprintf("展开分集/版本明细（%d 个文件）", len(allEvents)), strings.Join(detailSections, "")))
	}
	return b.String()
}

func renderShowEpisodeDetailsRich(g *mediaGroup) string {
	if len(g.entries) == 0 {
		return ""
	}
	limit := min(len(g.entries), maxRichDetailRows)
	rows := make([]string, 0, limit+2)
	rows = append(rows, richHeaderRow("集数", "大小", "方式"))
	for _, e := range g.entries[:limit] {
		label := e.ev.FileName
		if ep := formatEpisodeSummary([]ParsedMedia{e.parsed}); ep != "" {
			label = ep
		}
		mode := "上传"
		if e.ev.InstantHit {
			mode = "秒传"
		}
		rows = append(rows, richRow("<code>"+html.EscapeString(shortenText(label, 60))+"</code>", formatBytes(e.ev.Size), mode))
	}
	if len(g.entries) > limit {
		rows = append(rows, fmt.Sprintf("<tr><td colspan=\"3\"><i>… 其余 %d 集已省略</i></td></tr>", len(g.entries)-limit))
	}
	return richDetails(fmt.Sprintf("展开明细（%d 集）", len(g.entries)), richTable(rows...))
}

func splitUploadSTRMRich(allEvents []UploadSTRMEvent, groups []*mediaGroup) []string {
	var messages []string
	var cur []UploadSTRMEvent
	var curGroups []*mediaGroup
	flush := func() {
		if len(curGroups) == 0 {
			return
		}
		messages = append(messages, renderUploadSTRMRich(cur, curGroups))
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
			if utf16Len(renderUploadSTRMRich(trialEvents, trialGroups)) > telegramRichMaxUnits {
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

// FormatLifeSyncRichMessage renders batched 115 life-event linkage notifications as a compact
// Rich Message table with collapsible details so batch updates never spam the chat.
func FormatLifeSyncRichMessage(events []LifeSyncEvent) string {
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

	embyLabel := ""
	if embyMode != "" {
		switch embyMode {
		case "targeted":
			embyLabel = "定向刷新"
		case "full":
			embyLabel = "全库刷新"
		case "failed":
			embyLabel = "刷新失败"
		default:
			embyLabel = embyMode
		}
		if len(embyDirSet) > 0 {
			embyLabel += fmt.Sprintf("（%d 目录）", len(embyDirSet))
		}
	}

	grouped, standalone := buildLifeSyncGroups(items)
	var b strings.Builder
	b.WriteString("<b>🔄 115 生活事件联动</b>")
	if len(stats) > 0 {
		b.WriteString(" · " + strings.Join(stats, " / "))
	}
	b.WriteString("\n\n")

	// Single grouped show/movie with no standalone entries -> crisp 4-column card.
	if len(grouped) == 1 && len(standalone) == 0 {
		g := grouped[0]
		countLabel := fmt.Sprintf("%d 项", len(g.entries))
		rangeLabel := "-"
		if g.kind == MediaKindShow {
			countLabel = fmt.Sprintf("%d 集", len(g.entries))
			parsedList := make([]ParsedMedia, 0, len(g.entries))
			for _, e := range g.entries {
				parsedList = append(parsedList, e.parsed)
			}
			if ep := formatEpisodeSummary(parsedList); ep != "" {
				rangeLabel = ep
			}
		}
		cat := commonLifeSyncCategory(g.entries, g.kind)
		var rows []string
		rows = append(rows, richKVRow("动作", html.EscapeString(g.action), "数量", html.EscapeString(countLabel)))
		rows = append(rows, richKVRow("媒体", html.EscapeString(shortenText(displayTitle(g.title, g.year), 48)), "集数", html.EscapeString(rangeLabel)))
		if embyLabel != "" {
			rows = append(rows, richKVRow("类别", html.EscapeString(cat), "Emby", html.EscapeString(embyLabel)))
		} else {
			rows = append(rows, richSpanRow("类别", "<b>"+html.EscapeString(cat)+"</b>"))
		}
		if q := commonLifeSyncQuality(g.entries); q != "" {
			rows = append(rows, richSpanRow("质量", "<code>"+html.EscapeString(q)+"</code>"))
		}
		if g.dir != "" {
			rows = append(rows, richSpanRow("目录", "<code>"+html.EscapeString(shortenText(g.dir, 160))+"</code>"))
		}
		rows = append(rows, richSpanRow("时间", "<code>"+richTime(latest)+"</code>"))
		b.WriteString(richTable(rows...))

		limit := min(len(g.entries), maxRichDetailRows)
		detRows := make([]string, 0, limit+2)
		detRows = append(detRows, richHeaderRow("集数/文件", "分辨率"))
		for _, e := range g.entries[:limit] {
			lbl := path.Base(e.path)
			if g.kind == MediaKindShow {
				if ep := formatEpisodeSummary([]ParsedMedia{e.parsed}); ep != "" {
					lbl = ep
				}
			}
			res := e.parsed.Resolution
			if res == "" {
				res = "-"
			}
			detRows = append(detRows, richRow("<code>"+html.EscapeString(shortenText(lbl, 60))+"</code>", "<code>"+html.EscapeString(res)+"</code>"))
		}
		if len(g.entries) > limit {
			detRows = append(detRows, fmt.Sprintf("<tr><td colspan=\"2\"><i>… 其余 %d 项已省略</i></td></tr>", len(g.entries)-limit))
		}
		b.WriteString("\n" + richDetails(fmt.Sprintf("展开明细（%d 项）", len(g.entries)), richTable(detRows...)))
		return b.String()
	}

	// Mixed groups + standalone items -> summary table + compact change table + collapsed details.
	var sumRows []string
	if embyLabel != "" {
		sumRows = append(sumRows, richSpanRow("Emby", "<b>"+html.EscapeString(embyLabel)+"</b>"))
	} else if len(stats) == 0 {
		sumRows = append(sumRows, richSpanRow("变更", "<b>"+html.EscapeString(fmt.Sprintf("%d 项", len(items)))+"</b>"))
	}
	sumRows = append(sumRows, richSpanRow("时间", "<code>"+richTime(latest)+"</code>"))
	b.WriteString(richTable(sumRows...))

	var bodyRows []string
	bodyRows = append(bodyRows, richHeaderRow("动作", "内容", "数量"))
	rowCount := 0
	var detailBlocks []string

	for _, g := range grouped {
		if rowCount >= maxRichSummaryItemRows {
			break
		}
		info := displayTitle(g.title, g.year)
		cnt := fmt.Sprintf("%d 项", len(g.entries))
		if g.kind == MediaKindShow {
			parsedList := make([]ParsedMedia, 0, len(g.entries))
			for _, e := range g.entries {
				parsedList = append(parsedList, e.parsed)
			}
			if ep := formatEpisodeSummary(parsedList); ep != "" {
				info += " · " + ep
			}
			cnt = fmt.Sprintf("%d 集", len(g.entries))
		}
		bodyRows = append(bodyRows, richRow(html.EscapeString(g.action), html.EscapeString(shortenText(info, 64)), html.EscapeString(cnt)))
		rowCount++

		var detRows []string
		if g.dir != "" {
			detRows = append(detRows, fmt.Sprintf("<tr><td colspan=\"2\"><code>%s</code></td></tr>", html.EscapeString(shortenText(g.dir, 160))))
		}
		epLimit := min(len(g.entries), maxRichDetailRows)
		for _, e := range g.entries[:epLimit] {
			lbl := path.Base(e.path)
			if g.kind == MediaKindShow {
				if ep := formatEpisodeSummary([]ParsedMedia{e.parsed}); ep != "" {
					lbl = ep
				}
			}
			res := e.parsed.Resolution
			if res == "" {
				res = "-"
			}
			detRows = append(detRows, richRow("<code>"+html.EscapeString(shortenText(lbl, 60))+"</code>", "<code>"+html.EscapeString(res)+"</code>"))
		}
		if len(g.entries) > epLimit {
			detRows = append(detRows, fmt.Sprintf("<tr><td colspan=\"2\"><i>… 其余 %d 项已省略</i></td></tr>", len(g.entries)-epLimit))
		}
		detailBlocks = append(detailBlocks, "<b>"+html.EscapeString(g.action+" · "+displayTitle(g.title, g.year))+"</b>"+richTable(detRows...))
	}

	var standalonePaths []string
	for _, e := range standalone {
		if rowCount >= maxRichSummaryItemRows {
			break
		}
		it := e.item
		name := "未知路径"
		if e.path != "" {
			name = path.Base(e.path)
		}
		if strings.TrimSpace(it.Error) != "" {
			name += " (" + shortenText(it.Error, 48) + ")"
		} else if strings.TrimSpace(it.Detail) != "" {
			name += " (" + shortenText(it.Detail, 32) + ")"
		}
		bodyRows = append(bodyRows, richRow(html.EscapeString(it.Action), "<code>"+html.EscapeString(shortenText(name, 72))+"</code>", "1"))
		rowCount++
		if e.path != "" {
			standalonePaths = append(standalonePaths, richRow(html.EscapeString(it.Action), "<code>"+html.EscapeString(shortenText(e.path, 160))+"</code>"))
		}
	}
	if len(standalonePaths) > 0 {
		detRows := append([]string{richHeaderRow("动作", "路径")}, standalonePaths...)
		detailBlocks = append(detailBlocks, "<b>其他明细</b>"+richTable(detRows...))
	}

	if len(embyDirSet) > 0 {
		embyDirs := make([]string, 0, len(embyDirSet))
		for d := range embyDirSet {
			embyDirs = append(embyDirs, d)
		}
		sort.Strings(embyDirs)
		dirLimit := min(len(embyDirs), maxRichDetailRows)
		dirRows := make([]string, 0, dirLimit+1)
		for _, d := range embyDirs[:dirLimit] {
			dirRows = append(dirRows, richRow("<code>"+html.EscapeString(shortenText(d, 160))+"</code>"))
		}
		if len(embyDirs) > dirLimit {
			dirRows = append(dirRows, fmt.Sprintf("<tr><td><i>… 其余 %d 个目录已省略</i></td></tr>", len(embyDirs)-dirLimit))
		}
		detailBlocks = append(detailBlocks, "<b>Emby 刷新目录</b>"+richTable(dirRows...))
	}

	totalRows := len(grouped) + len(standalone)
	if totalRows > rowCount {
		bodyRows = append(bodyRows, fmt.Sprintf("<tr><td colspan=\"3\"><i>… 其余 %d 项已省略</i></td></tr>", totalRows-rowCount))
	}
	if len(bodyRows) > 1 {
		b.WriteString("\n" + richTable(bodyRows...))
	}
	if len(detailBlocks) > 0 {
		b.WriteString("\n" + richDetails(fmt.Sprintf("展开路径与明细（%d 项）", len(items)), strings.Join(detailBlocks, "\n")))
	}
	return b.String()
}

func commonLifeSyncCategory(entries []lifeSyncEntry, kind MediaKind) string {
	var cat string
	for _, e := range entries {
		c := strings.TrimSpace(e.parsed.Category)
		if c == "" {
			continue
		}
		if cat == "" {
			cat = c
		} else if cat != c {
			return defaultKindCategory(kind)
		}
	}
	if cat != "" {
		return cat
	}
	return defaultKindCategory(kind)
}

func commonLifeSyncQuality(entries []lifeSyncEntry) string {
	var q string
	for _, e := range entries {
		v := strings.TrimSpace(e.parsed.Quality)
		if v == "" {
			v = strings.TrimSpace(e.parsed.Resolution)
		}
		if v == "" {
			continue
		}
		if q == "" {
			q = v
		} else if q != v {
			return commonLifeSyncResolution(entries)
		}
	}
	return q
}

// FormatUploadFailureRichMessages renders batched 115 upload failure alerts as compact Rich tables.
func FormatUploadFailureRichMessages(events []UploadFailureEvent) []string {
	if len(events) == 0 {
		return nil
	}
	latest := events[len(events)-1].OccurredAt
	ruleSet := make(map[string]struct{})
	for _, ev := range events {
		if rn := strings.TrimSpace(ev.RuleName); rn != "" {
			ruleSet[rn] = struct{}{}
		}
	}
	rulesText := joinRulesText(ruleSet)
	if rulesText == "" {
		rulesText = "-"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "<b>❌ 115 上传失败</b> · %d 个文件\n\n", len(events))
	if len(events) == 1 {
		ev := events[0]
		name := itemDisplayName(ev.RemotePath, ev.FileName)
		rows := []string{
			richKVRow("状态", "失败", "规则", html.EscapeString(rulesText)),
			richSpanRow("文件", "<code>"+html.EscapeString(shortenText(name, 140))+"</code>"),
		}
		if strings.TrimSpace(ev.Error) != "" {
			rows = append(rows, richSpanRow("原因", "<code>"+html.EscapeString(shortenText(ev.Error, maxErrorRunes))+"</code>"))
		}
		rows = append(rows, richSpanRow("时间", "<code>"+richTime(latest)+"</code>"))
		b.WriteString(richTable(rows...))
		return []string{b.String()}
	}

	b.WriteString(richTable(
		richKVRow("失败数", fmt.Sprintf("%d", len(events)), "规则", html.EscapeString(rulesText)),
		richSpanRow("时间", "<code>"+richTime(latest)+"</code>"),
	))
	limit := min(len(events), maxRichSummaryItemRows)
	rows := make([]string, 0, limit+2)
	rows = append(rows, richHeaderRow("文件", "原因"))
	for _, ev := range events[:limit] {
		name := itemDisplayName(ev.RemotePath, ev.FileName)
		errText := shortenText(ev.Error, 96)
		if errText == "" {
			errText = "未知错误"
		}
		rows = append(rows, richRow("<code>"+html.EscapeString(shortenText(name, 64))+"</code>", "<code>"+html.EscapeString(errText)+"</code>"))
	}
	if len(events) > limit {
		rows = append(rows, fmt.Sprintf("<tr><td colspan=\"2\"><i>… 其余 %d 个失败任务请前往记录中心查看</i></td></tr>", len(events)-limit))
	}
	b.WriteString("\n" + richTable(rows...))
	return []string{b.String()}
}

// FormatUploadLinkageFailureRichMessages renders post-upload linkage failures as compact Rich tables.
func FormatUploadLinkageFailureRichMessages(events []UploadLinkageFailureEvent) []string {
	if len(events) == 0 {
		return nil
	}
	latest := events[len(events)-1].OccurredAt
	var b strings.Builder
	fmt.Fprintf(&b, "<b>⚠️ 上传完成但联动失败</b> · %d 项\n\n", len(events))
	b.WriteString(richTable(
		richKVRow("失败项", fmt.Sprintf("%d", len(events)), "时间", richTime(latest)),
	))
	limit := min(len(events), maxRichSummaryItemRows)
	rows := make([]string, 0, limit+2)
	rows = append(rows, richHeaderRow("环节", "文件", "原因"))
	for _, ev := range events[:limit] {
		stage := "联动处理"
		switch ev.Stage {
		case "strm":
			stage = "生成 STRM"
		case "subtitle":
			stage = "保存字幕"
		case "delete_local":
			stage = "删除本地"
		}
		name := itemDisplayName(ev.RemotePath, ev.FileName)
		errText := shortenText(ev.Error, 80)
		if errText == "" {
			errText = "-"
		}
		rows = append(rows, richRow(html.EscapeString(stage), "<code>"+html.EscapeString(shortenText(name, 56))+"</code>", "<code>"+html.EscapeString(errText)+"</code>"))
	}
	if len(events) > limit {
		rows = append(rows, fmt.Sprintf("<tr><td colspan=\"3\"><i>… 其余 %d 项请查看日志</i></td></tr>", len(events)-limit))
	}
	b.WriteString("\n" + richTable(rows...))
	return []string{b.String()}
}

// FormatEmbyDeleteRichMessages renders batched Emby-to-115 deletion linkage results as a compact Rich table.
func FormatEmbyDeleteRichMessages(events []EmbyDeleteEvent) []string {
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
	var b strings.Builder
	b.WriteString(title + "\n\n")
	rows := []string{
		richKVRow("已删云盘", fmt.Sprintf("%d 项", len(deleted)), "失败", fmt.Sprintf("%d 项", len(failed))),
		richKVRow("清理索引", fmt.Sprintf("%d 条", indexDeleted), "时间", richTime(latest)),
	}
	b.WriteString(richTable(rows...))

	var detRows []string
	detRows = append(detRows, richHeaderRow("状态", "类型", "路径"))
	total := 0
	addItems := func(status string, items []EmbyDeleteItem, withErr bool) {
		limit := min(len(items), maxRichDetailRows)
		for _, it := range items[:limit] {
			tp := it.ItemType
			if tp == "" {
				tp = "-"
			}
			val := "<code>" + html.EscapeString(shortenText(it.Path, 140)) + "</code>"
			if withErr && strings.TrimSpace(it.Error) != "" {
				val += " · <code>" + html.EscapeString(shortenText(it.Error, 96)) + "</code>"
			}
			detRows = append(detRows, richRow(status, "<code>"+html.EscapeString(tp)+"</code>", val))
			total++
		}
		if len(items) > limit {
			detRows = append(detRows, fmt.Sprintf("<tr><td colspan=\"3\"><i>… 其余 %d 项已省略</i></td></tr>", len(items)-limit))
		}
	}
	addItems("成功", deleted, false)
	addItems("失败", failed, true)
	b.WriteString("\n" + richDetails(fmt.Sprintf("展开明细（%d 项）", len(deleted)+len(failed)), richTable(detRows...)))
	return []string{b.String()}
}

// FormatAccountAuthAlertRichMessage renders a 115 credential invalidation alert as a compact Rich table.
func FormatAccountAuthAlertRichMessage(ev AccountAuthAlertEvent) string {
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
	b.WriteString("<b>⚠️ 115 凭据失效告警</b>\n\n")
	rows := []string{
		richKVRow("账号", html.EscapeString(acct), "凭据", html.EscapeString(cred)),
		richKVRow("状态", "已失效", "时间", richTime(ev.OccurredAt)),
	}
	if strings.TrimSpace(ev.Reason) != "" {
		rows = append(rows, richSpanRow("原因", "<code>"+html.EscapeString(shortenText(ev.Reason, maxErrorRunes))+"</code>"))
	}
	rows = append(rows, richSpanRow("建议", "请前往账号管理页面重新扫码授权或更新凭据"))
	b.WriteString(richTable(rows...))
	return b.String()
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
