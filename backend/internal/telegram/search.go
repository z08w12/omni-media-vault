package telegram

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/video-site/backend/internal/applog"
	"github.com/video-site/backend/internal/catalog"
	"github.com/video-site/backend/internal/ytdlp"
)

const (
	searchPageSize       = 6
	searchMaxResults     = 24
	searchSessionTTL     = 30 * time.Minute
	searchMaxSessions    = 100
	searchCallbackPrefix = "fs:"
)

type searchSession struct {
	ID        string
	UserID    int64
	ChatID    int64
	Query     string
	Mode      string
	Page      int
	Items     []MTProtoSearchItem
	Queued    map[int]bool
	CreatedAt time.Time
}

func parseFindCommand(text string) (isFind bool, query string, mode string) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false, "", ""
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return false, "", ""
	}
	cmd := strings.ToLower(strings.Split(fields[0], "@")[0])
	if cmd != "/"+commandFind && cmd != "/so" && cmd != "/search" {
		return false, "", ""
	}

	rest := strings.TrimSpace(trimmed[len(fields[0]):])
	mode = "default"
	if rest == "-v" || strings.HasPrefix(rest, "-v ") {
		mode = "video"
		rest = strings.TrimSpace(strings.TrimPrefix(rest, "-v"))
	} else if rest == "-a" || strings.HasPrefix(rest, "-a ") {
		mode = "all"
		rest = strings.TrimSpace(strings.TrimPrefix(rest, "-a"))
	}
	return true, rest, mode
}

func (s *Service) newSearchSession(userID, chatID int64, query, mode string, items []MTProtoSearchItem) *searchSession {
	var raw [4]byte
	_, _ = rand.Read(raw[:])
	sid := hex.EncodeToString(raw[:])
	now := time.Now()
	sess := &searchSession{
		ID:        sid,
		UserID:    userID,
		ChatID:    chatID,
		Query:     query,
		Mode:      mode,
		Page:      0,
		Items:     items,
		Queued:    make(map[int]bool),
		CreatedAt: now,
	}

	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	if s.searchSessions == nil {
		s.searchSessions = make(map[string]*searchSession)
	}
	// Evict expired sessions and cap total entries.
	for k, v := range s.searchSessions {
		if now.Sub(v.CreatedAt) > searchSessionTTL {
			delete(s.searchSessions, k)
		}
	}
	for len(s.searchSessions) >= searchMaxSessions {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range s.searchSessions {
			if oldestKey == "" || v.CreatedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.CreatedAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.searchSessions, oldestKey)
	}
	s.searchSessions[sid] = sess
	return sess
}

func (s *Service) getSearchSession(sid string) *searchSession {
	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	sess, ok := s.searchSessions[sid]
	if !ok {
		return nil
	}
	if time.Since(sess.CreatedAt) > searchSessionTTL {
		delete(s.searchSessions, sid)
		return nil
	}
	return sess
}

func (s *Service) executeSearch(ctx context.Context, query, mode string, limit int) (*MTProtoSearchResult, error) {
	if s.searchMTProto != nil {
		return s.searchMTProto(ctx, query, mode, limit)
	}
	return SearchMTProtoMessages(ctx, s.cfg.APIID, s.cfg.APIHash, s.cfg.SessionString, query, mode, limit)
}

func (s *Service) runFindCommand(chatID, replyToMsgID, userID int64, query, mode string) {
	baseCtx := s.runCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(baseCtx, 35*time.Second)
	defer cancel()

	s.mu.RLock()
	c := s.client
	s.mu.RUnlock()
	if c == nil {
		return
	}

	// Immediately reply with searching status so the user gets instant feedback.
	var placeholder struct {
		ID int64 `json:"message_id"`
	}
	sendReq := map[string]any{
		"chat_id":              chatID,
		"text":                 fmt.Sprintf("🔍 <b>正在跨频道搜索</b> <code>%s</code>…", messageText(query, 64)),
		"parse_mode":           "HTML",
		"link_preview_options": map[string]bool{"is_disabled": true},
	}
	if replyToMsgID > 0 {
		sendReq["reply_parameters"] = map[string]any{
			"message_id":                  replyToMsgID,
			"allow_sending_without_reply": true,
		}
	}
	_ = c.call(ctx, "sendMessage", sendReq, &placeholder)

	res, err := s.executeSearch(ctx, query, mode, searchMaxResults)
	if err != nil {
		applog.Warn(ctx, "TG 跨频道搜索失败", err, applog.Fields{Component: "telegram", Stage: "search"})
		errText := fmt.Sprintf("❌ <b>跨频道搜索失败</b>\n关键词：<code>%s</code>\n%s", messageText(query, 64), messageText(err.Error(), 240))
		s.editOrSendSearchMessage(ctx, c, chatID, placeholder.ID, replyToMsgID, errText, nil)
		return
	}

	sess := s.newSearchSession(userID, chatID, query, mode, res.Items)
	text, markup := renderSearchPage(sess)
	s.editOrSendSearchMessage(ctx, c, chatID, placeholder.ID, replyToMsgID, text, markup)
}

func (s *Service) editOrSendSearchMessage(ctx context.Context, c *client, chatID, editMsgID, replyToMsgID int64, text string, markup map[string]any) {
	req := map[string]any{
		"chat_id":              chatID,
		"text":                 text,
		"parse_mode":           "HTML",
		"link_preview_options": map[string]bool{"is_disabled": true},
	}
	if markup != nil {
		req["reply_markup"] = markup
	}
	if editMsgID > 0 {
		req["message_id"] = editMsgID
		if err := c.call(ctx, "editMessageText", req, nil); err == nil {
			return
		}
		delete(req, "message_id")
	}
	if replyToMsgID > 0 {
		req["reply_parameters"] = map[string]any{
			"message_id":                  replyToMsgID,
			"allow_sending_without_reply": true,
		}
	}
	_ = c.call(ctx, "sendMessage", req, nil)
}

func (s *Service) answerCallback(ctx context.Context, c *client, callbackID, text string, showAlert bool) {
	if c == nil || callbackID == "" {
		return
	}
	ansCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	payload := map[string]any{
		"callback_query_id": callbackID,
	}
	if text != "" {
		payload["text"] = text
	}
	if showAlert {
		payload["show_alert"] = true
	}
	_ = c.call(ansCtx, "answerCallbackQuery", payload, nil)
}

func (s *Service) acceptCallbackQuery(ctx context.Context, u update) error {
	cq := u.CallbackQuery
	botID := s.BotID()
	r := catalog.TelegramReceipt{
		BotID:     botID,
		UpdateID:  u.ID,
		MessageID: -u.ID - 1,
		SenderID:  cq.From.ID,
		Response:  "__ignore__",
	}
	if cq.Message != nil {
		r.ChatID = cq.Message.Chat.ID
	} else {
		r.ChatID = cq.From.ID
	}

	s.mu.RLock()
	c := s.client
	s.mu.RUnlock()

	if !s.Allowed(cq.From.ID) {
		go s.answerCallback(context.Background(), c, cq.ID, "🔒 无权限操作", true)
		return s.cat.AcceptTelegramUpdateWithTags(ctx, r, nil, "", "", s.cfg.MaxPendingJobs, nil)
	}

	if !strings.HasPrefix(cq.Data, searchCallbackPrefix) {
		go s.answerCallback(context.Background(), c, cq.ID, "", false)
		return s.cat.AcceptTelegramUpdateWithTags(ctx, r, nil, "", "", s.cfg.MaxPendingJobs, nil)
	}

	parts := strings.Split(strings.TrimPrefix(cq.Data, searchCallbackPrefix), ":")
	if len(parts) != 3 {
		go s.answerCallback(context.Background(), c, cq.ID, "操作参数无效", false)
		return s.cat.AcceptTelegramUpdateWithTags(ctx, r, nil, "", "", s.cfg.MaxPendingJobs, nil)
	}
	sid, action, arg := parts[0], parts[1], parts[2]
	sess := s.getSearchSession(sid)
	if sess == nil || sess.UserID != cq.From.ID {
		go s.answerCallback(context.Background(), c, cq.ID, "搜索结果已过期，请重新发送 /find 关键词", true)
		return s.cat.AcceptTelegramUpdateWithTags(ctx, r, nil, "", "", s.cfg.MaxPendingJobs, nil)
	}

	switch action {
	case "p":
		page, err := strconv.Atoi(arg)
		if err == nil {
			s.searchMu.Lock()
			maxPage := searchTotalPages(len(sess.Items)) - 1
			if page < 0 {
				page = 0
			}
			if page > maxPage {
				page = maxPage
			}
			sess.Page = page
			text, markup := renderSearchPage(sess)
			s.searchMu.Unlock()
			if cq.Message != nil {
				go func(chatID, msgID int64, cbID, txt string, mk map[string]any) {
					s.editOrSendSearchMessage(context.Background(), c, chatID, msgID, 0, txt, mk)
					s.answerCallback(context.Background(), c, cbID, "", false)
				}(cq.Message.Chat.ID, cq.Message.ID, cq.ID, text, markup)
			} else {
				go s.answerCallback(context.Background(), c, cq.ID, "", false)
			}
		} else {
			go s.answerCallback(context.Background(), c, cq.ID, "", false)
		}
		return s.cat.AcceptTelegramUpdateWithTags(ctx, r, nil, "", "", s.cfg.MaxPendingJobs, nil)

	case "m":
		newMode := arg
		if newMode != "default" && newMode != "video" && newMode != "all" {
			go s.answerCallback(context.Background(), c, cq.ID, "未知模式", false)
			return s.cat.AcceptTelegramUpdateWithTags(ctx, r, nil, "", "", s.cfg.MaxPendingJobs, nil)
		}
		if err := s.cat.AcceptTelegramUpdateWithTags(ctx, r, nil, "", "", s.cfg.MaxPendingJobs, nil); err != nil {
			return err
		}
		go func(chatID, msgID int64, cbID string) {
			s.answerCallback(context.Background(), c, cbID, "正在切换筛选模式…", false)
			baseCtx := s.runCtx
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			searchCtx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
			defer cancel()
			res, err := s.executeSearch(searchCtx, sess.Query, newMode, searchMaxResults)
			if err != nil {
				applog.Warn(searchCtx, "TG 跨频道搜索切换模式失败", err, applog.Fields{Component: "telegram", Stage: "search"})
				return
			}
			s.searchMu.Lock()
			sess.Mode = newMode
			sess.Page = 0
			sess.Items = res.Items
			sess.Queued = make(map[int]bool)
			sess.CreatedAt = time.Now()
			text, markup := renderSearchPage(sess)
			s.searchMu.Unlock()
			if msgID > 0 {
				s.editOrSendSearchMessage(searchCtx, c, chatID, msgID, 0, text, markup)
			}
		}(r.ChatID, messageIDOf(cq.Message), cq.ID)
		return nil

	case "s":
		idx, err := strconv.Atoi(arg)
		s.searchMu.Lock()
		if err != nil || idx < 0 || idx >= len(sess.Items) {
			s.searchMu.Unlock()
			go s.answerCallback(context.Background(), c, cq.ID, "条目不存在", false)
			return s.cat.AcceptTelegramUpdateWithTags(ctx, r, nil, "", "", s.cfg.MaxPendingJobs, nil)
		}
		item := sess.Items[idx]
		s.searchMu.Unlock()

		if existingID, err := s.cat.TelegramVideoID(ctx, botID, item.UniqueID); err == nil && existingID != "" {
			s.searchMu.Lock()
			sess.Queued[idx] = true
			text, markup := renderSearchPage(sess)
			s.searchMu.Unlock()
			if cq.Message != nil {
				go s.editOrSendSearchMessage(context.Background(), c, cq.Message.Chat.ID, cq.Message.ID, 0, text, markup)
			}
			go s.answerCallback(context.Background(), c, cq.ID, "✅ 这个帖子已经转存过", false)
			return s.cat.AcceptTelegramUpdateWithTags(ctx, r, nil, "", "", s.cfg.MaxPendingJobs, nil)
		}

		var random [12]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		jobID := "tg-" + hex.EncodeToString(random[:])
		source := &catalog.TelegramSource{
			BotID:    botID,
			SenderID: cq.From.ID,
			FileID:   item.UniqueID,
			UniqueID: item.UniqueID,
			FileName: item.URL,
			Size:     0,
			MIME:     "video/mp4",
		}
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = fmt.Sprintf("Telegram-%s-%d", item.Channel, item.MsgID)
		}
		tags := append([]string{"Telegram"}, ytdlp.ExtractHashtags(item.Title)...)
		r.Response = ""
		if err := s.cat.AcceptTelegramUpdateWithTags(ctx, r, source, jobID, title, s.cfg.MaxPendingJobs, tags); err != nil {
			return err
		}
		s.wakeImportWorker()

		s.searchMu.Lock()
		sess.Queued[idx] = true
		text, markup := renderSearchPage(sess)
		s.searchMu.Unlock()
		if cq.Message != nil {
			go s.editOrSendSearchMessage(context.Background(), c, cq.Message.Chat.ID, cq.Message.ID, 0, text, markup)
		}
		go s.answerCallback(context.Background(), c, cq.ID, fmt.Sprintf("✅ #%d 已加入转存队列", idx+1), false)
		return nil

	default:
		go s.answerCallback(context.Background(), c, cq.ID, "", false)
		return s.cat.AcceptTelegramUpdateWithTags(ctx, r, nil, "", "", s.cfg.MaxPendingJobs, nil)
	}
}

func messageIDOf(m *message) int64 {
	if m == nil {
		return 0
	}
	return m.ID
}

func searchTotalPages(total int) int {
	if total <= 0 {
		return 1
	}
	return (total + searchPageSize - 1) / searchPageSize
}

func searchModeLabel(mode string) string {
	switch mode {
	case "video":
		return "仅视频"
	case "all":
		return "全群组"
	default:
		return "综合"
	}
}

func formatSearchDuration(sec int) string {
	if sec <= 0 {
		return ""
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func formatSearchSize(size int64) string {
	if size <= 0 {
		return ""
	}
	const mb = 1024 * 1024
	const gb = 1024 * mb
	if size >= gb {
		return fmt.Sprintf("%.1fGB", float64(size)/float64(gb))
	}
	if size >= mb {
		return fmt.Sprintf("%dMB", size/mb)
	}
	return fmt.Sprintf("%dKB", max(int64(1), size/1024))
}

func formatSearchViews(views int64) string {
	if views <= 0 {
		return ""
	}
	if views >= 10000 {
		return fmt.Sprintf("👁%.1fw", float64(views)/10000.0)
	}
	return fmt.Sprintf("👁%d", views)
}

func renderSearchPage(sess *searchSession) (string, map[string]any) {
	total := len(sess.Items)
	pages := searchTotalPages(total)
	page := sess.Page
	if page < 0 {
		page = 0
	}
	if page >= pages {
		page = pages - 1
	}

	var b strings.Builder
	fmt.Fprintf(&b, "🔍 <b>跨频道搜片</b>：<code>%s</code>\n", messageText(sess.Query, 64))
	fmt.Fprintf(&b, "筛选：%s · 共 %d 条（第 %d/%d 页）\n", searchModeLabel(sess.Mode), total, page+1, pages)

	var rows [][]map[string]string
	if total == 0 {
		b.WriteString("\n未找到匹配的频道视频或资源帖，可点击下方切换筛选模式或换个关键词试试。")
	} else {
		start := page * searchPageSize
		end := start + searchPageSize
		if end > total {
			end = total
		}
		var saveBtns []map[string]string
		for i := start; i < end; i++ {
			it := sess.Items[i]
			icon := "🎬"
			if it.Kind == "photo_comments" {
				icon = "🖼💬"
			} else if it.Kind == "photo" {
				icon = "🖼"
			}
			var meta []string
			if d := formatSearchDuration(it.Duration); d != "" {
				meta = append(meta, d)
			}
			if sz := formatSearchSize(it.Size); sz != "" {
				meta = append(meta, sz)
			}
			if it.Replies > 0 {
				meta = append(meta, fmt.Sprintf("💬%d", it.Replies))
			}
			if vw := formatSearchViews(it.Views); vw != "" {
				meta = append(meta, vw)
			}
			metaStr := ""
			if len(meta) > 0 {
				metaStr = " · " + strings.Join(meta, " · ")
			}

			chatLabel := messageText(it.ChatTitle, 28)
			if it.URL != "" {
				chatLabel = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(it.URL), chatLabel)
			}
			title := messageText(it.Title, 64)
			fmt.Fprintf(&b, "\n<b>%d.</b> %s %s%s\n   %s", i+1, icon, chatLabel, metaStr, title)

			btnLabel := fmt.Sprintf("⬇️ #%d", i+1)
			if sess.Queued[i] {
				btnLabel = fmt.Sprintf("✅ #%d", i+1)
			}
			saveBtns = append(saveBtns, map[string]string{
				"text":          btnLabel,
				"callback_data": fmt.Sprintf("%s%s:s:%d", searchCallbackPrefix, sess.ID, i),
			})
		}
		for i := 0; i < len(saveBtns); i += 3 {
			j := i + 3
			if j > len(saveBtns) {
				j = len(saveBtns)
			}
			rows = append(rows, saveBtns[i:j])
		}
	}

	// Mode switcher row
	modeOpts := []struct {
		key, label string
	}{
		{"default", "综合"},
		{"video", "仅视频"},
		{"all", "全群组"},
	}
	var modeRow []map[string]string
	for _, opt := range modeOpts {
		label := opt.label
		if sess.Mode == opt.key {
			label = "• " + label
		}
		modeRow = append(modeRow, map[string]string{
			"text":          label,
			"callback_data": fmt.Sprintf("%s%s:m:%s", searchCallbackPrefix, sess.ID, opt.key),
		})
	}
	rows = append(rows, modeRow)

	// Pagination row
	if pages > 1 {
		var navRow []map[string]string
		if page > 0 {
			navRow = append(navRow, map[string]string{
				"text":          "⬅️ 上一页",
				"callback_data": fmt.Sprintf("%s%s:p:%d", searchCallbackPrefix, sess.ID, page-1),
			})
		}
		navRow = append(navRow, map[string]string{
			"text":          fmt.Sprintf("%d / %d", page+1, pages),
			"callback_data": fmt.Sprintf("%s%s:p:%d", searchCallbackPrefix, sess.ID, page),
		})
		if page < pages-1 {
			navRow = append(navRow, map[string]string{
				"text":          "下一页 ➡️",
				"callback_data": fmt.Sprintf("%s%s:p:%d", searchCallbackPrefix, sess.ID, page+1),
			})
		}
		rows = append(rows, navRow)
	}

	markup := map[string]any{"inline_keyboard": rows}
	return b.String(), markup
}
