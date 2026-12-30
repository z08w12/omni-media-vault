package telegram

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/video-site/backend/internal/catalog"
	"github.com/video-site/backend/internal/config"
	"github.com/video-site/backend/internal/drives/telegramstorage"
	"github.com/video-site/backend/internal/mediaimport"
	"github.com/video-site/backend/internal/videoname"
	"github.com/video-site/backend/internal/ytdlp"
)

type Status struct {
	Enabled              bool            `json:"enabled"`
	State                string          `json:"state"`
	BotID                string          `json:"botId"`
	Username             string          `json:"username"`
	Error                string          `json:"error"`
	LastPoll             time.Time       `json:"lastPoll"`
	LastMessage          time.Time       `json:"lastMessage"`
	CacheAvailableBytes  int64           `json:"cacheAvailableBytes"`
	DiskReserveBytes     int64           `json:"diskReserveBytes"`
	NotificationFailures int             `json:"notificationFailures"`
	Config               config.Telegram `json:"config"`
}
type Service struct {
	wakeImports      func()
	onVideoUploaded  func(v *catalog.Video)
	statusTimezone   func() string // Optional live timezone provider, assigned before Start.
	statusReserve    func() int64  // Optional live disk reserve provider.
	cfg              config.Telegram
	token            string
	runCtx           context.Context
	cat              *catalog.Catalog
	uploadDir        string
	reserve          int64
	mu               sync.RWMutex
	control          sync.Mutex
	mediaGroupMu     sync.Mutex
	mediaGroupsReady bool
	status           Status
	client           *client
	progressEditsMu  sync.Mutex
	progressEdits    map[string]time.Time
	searchMu         sync.Mutex
	searchSessions   map[string]*searchSession
	searchMTProto    func(ctx context.Context, query, mode string, limit int) (*MTProtoSearchResult, error)
	botID            int64
	wg               sync.WaitGroup
	cancel           context.CancelFunc
}

func New(cfg config.Telegram, token string, cat *catalog.Catalog, uploadDir string, reserve int64) *Service {
	return &Service{
		cfg:           cfg,
		token:         token,
		cat:           cat,
		uploadDir:     uploadDir,
		reserve:       reserve,
		status:         Status{Enabled: cfg.Enabled, State: "disabled", Config: cfg},
		progressEdits:  make(map[string]time.Time),
		searchSessions: make(map[string]*searchSession),
	}
}
func (s *Service) SetWake(wake func()) { s.mu.Lock(); s.wakeImports = wake; s.mu.Unlock() }
func (s *Service) SetOnVideoUploaded(fn func(v *catalog.Video)) {
	s.mu.Lock()
	s.onVideoUploaded = fn
	s.mu.Unlock()
}

func (s *Service) Start(ctx context.Context) {
	if !s.cfg.Enabled {
		return
	}
	ctx, s.cancel = context.WithCancel(ctx)
	s.runCtx = ctx
	s.wg.Add(4)
	go func() { defer s.wg.Done(); s.receive(ctx) }()
	go func() { defer s.wg.Done(); s.notify(ctx) }()
	go func() { defer s.wg.Done(); s.processMediaGroups(ctx) }()
	go func() { defer s.wg.Done(); s.syncCommandMenu(ctx) }()
}
func (s *Service) Shutdown(ctx context.Context) error {
	if s.cancel != nil {
		s.cancel()
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *Service) getReserve() int64 {
	s.mu.RLock()
	fn := s.statusReserve
	reserve := s.reserve
	s.mu.RUnlock()
	if fn != nil {
		if r := fn(); r > 0 {
			return r
		}
	}
	if reserve > 0 {
		return reserve
	}
	return 1 << 30
}

func (s *Service) Status() Status {
	s.mu.RLock()
	out := s.status
	s.mu.RUnlock()
	out.DiskReserveBytes = s.getReserve()
	if n, err := mediaimport.AvailableBytes(s.cfg.LocalFilesRoot); err == nil {
		out.CacheAvailableBytes = n
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if out.BotID != "" {
		id, _ := strconv.ParseInt(out.BotID, 10, 64)
		out.NotificationFailures = s.cat.TelegramNotificationFailures(ctx, id)
	}
	return out
}
func (s *Service) Available() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status.State == "connected"
}
func (s *Service) setState(state string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.State = state
	s.mediaGroupsReady = false
	s.status.Error = ""
	if err != nil {
		s.status.Error = err.Error()
	}
}
func (s *Service) Allowed(id int64) bool {
	for _, allowed := range s.cfg.AllowedUserIDs {
		if allowed == id {
			return true
		}
	}
	return false
}
func (s *Service) BotID() int64 { s.mu.RLock(); defer s.mu.RUnlock(); return s.botID }
func (s *Service) Resume(ctx context.Context) error {
	s.control.Lock()
	defer s.control.Unlock()
	if !s.cfg.Enabled {
		return errors.New("请先在面板启用 Telegram")
	}
	c, u, err := checkConnection(ctx, s.cfg, s.token)
	if err != nil {
		return err
	}
	if _, _, err = s.cat.TelegramOffset(ctx, u.ID); err != nil {
		return err
	}
	if err = s.cat.ResumeTelegram(ctx, u.ID); err != nil {
		return err
	}
	s.mu.Lock()
	s.client = c
	s.botID = u.ID
	s.mu.Unlock()
	s.setState("connecting", nil)
	return nil
}
func (s *Service) PreparePolling(ctx context.Context) error {
	s.control.Lock()
	defer s.control.Unlock()
	if s.Available() {
		return errors.New("机器人正在接收消息，无需切换")
	}
	c, err := newClient(s.cfg.APIBaseURL, s.token)
	if err != nil {
		return err
	}
	return c.call(ctx, "deleteWebhook", map[string]any{"drop_pending_updates": false}, nil)
}
func TestConnection(ctx context.Context, cfg config.Telegram, token string) (string, error) {
	if err := cfg.Validate(); err != nil {
		return "", err
	}
	_, u, err := checkConnection(ctx, cfg, token)
	return u.Username, err
}
func checkConnection(ctx context.Context, cfg config.Telegram, token string) (*client, user, error) {
	c, err := newClient(cfg.APIBaseURL, token)
	if err != nil {
		return nil, user{}, err
	}
	var u user
	if err = c.call(ctx, "getMe", struct{}{}, &u); err != nil {
		return nil, u, err
	}
	if u.ID <= 0 {
		return nil, u, errors.New("机器人身份无效")
	}
	var hook struct {
		URL string `json:"url"`
	}
	if err = c.call(ctx, "getWebhookInfo", struct{}{}, &hook); err != nil {
		return nil, u, err
	}
	if hook.URL != "" {
		return nil, u, errors.New("机器人已有 webhook，请先切换为轮询接收")
	}
	dir, err := os.Open(cfg.LocalFilesRoot)
	if err != nil {
		return nil, u, errors.New("无法读取共享视频目录")
	}
	defer dir.Close()
	if info, err := dir.Stat(); err != nil || !info.IsDir() {
		return nil, u, errors.New("共享视频路径不是目录")
	}
	return c, u, nil
}
func wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func (s *Service) receive(ctx context.Context) {
	for ctx.Err() == nil {
		s.control.Lock()
		checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		c, u, err := checkConnection(checkCtx, s.cfg, s.token)
		cancel()
		if err == nil {
			s.mu.Lock()
			s.client = c
			s.botID = u.ID
			s.status.BotID = strconv.FormatInt(u.ID, 10)
			s.status.Username = u.Username
			s.mu.Unlock()
		}
		s.control.Unlock()
		if err != nil {
			s.setState("error", err)
			if !wait(ctx, 10*time.Second) {
				return
			}
			continue
		}
		offset, paused, err := s.cat.TelegramOffset(ctx, u.ID)
		if err != nil {
			s.setState("error", errors.New("无法读取 Telegram 接收状态"))
			if !wait(ctx, 5*time.Second) {
				return
			}
			continue
		}
		if paused {
			s.setState("needs_reconnect", errors.New("备份已恢复，请检查连接后恢复接收"))
			if !wait(ctx, 5*time.Second) {
				return
			}
			continue
		}
		s.setState("connected", nil)
		for ctx.Err() == nil {
			pollCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
			var updates []update
			err = c.call(pollCtx, "getUpdates", map[string]any{"offset": offset, "timeout": 30, "allowed_updates": []string{"message", "callback_query"}}, &updates)
			cancel()
			if err != nil {
				var apiErr *APIError
				if errors.As(err, &apiErr) && apiErr.Code == 409 {
					s.setState("conflict", errors.New("同一机器人有其他接收实例，请停止其他实例后重启"))
					return
				}
				s.setState("error", err)
				delay := 10 * time.Second
				if errors.As(err, &apiErr) && apiErr.RetryAfter > delay {
					delay = apiErr.RetryAfter
				}
				if !wait(ctx, delay) {
					return
				}
				break
			}
			s.mu.Lock()
			s.status.LastPoll = time.Now()
			s.mu.Unlock()
			// Admit a complete polling batch before the album worker can flush.
			// On reconnect, first drain a successful poll so buffered messages do
			// not publish before captions still waiting at the Bot API arrive.
			s.mediaGroupMu.Lock()
			for _, u := range updates {
				if err = s.accept(ctx, u); err != nil {
					s.setState("error", errors.New("保存 TG 消息失败，稍后重试"))
					break
				}
				offset = u.ID + 1
				s.mu.Lock()
				s.status.LastMessage = time.Now()
				s.mu.Unlock()
			}
			s.mu.Lock()
			s.mediaGroupsReady = err == nil
			s.mu.Unlock()
			s.mediaGroupMu.Unlock()
			if err != nil {
				if !wait(ctx, 5*time.Second) {
					return
				}
				break
			}
		}
	}
}
func (s *Service) accept(ctx context.Context, u update) error {
	if u.CallbackQuery != nil {
		return s.acceptCallbackQuery(ctx, u)
	}
	// Keep the fallback timestamp in the buffered message too, so collecting an
	// album or restarting the receiver does not change an untitled video's name.
	if m := u.Message; m != nil && m.Date <= 0 {
		m.Date = time.Now().Unix()
	}
	if m := u.Message; m != nil && m.Chat.Type == "private" && s.Allowed(m.From.ID) {
		if isFind, query, mode := parseFindCommand(m.Text); isFind && query != "" && s.cfg.UserClientEnabled && s.cfg.APIID != "" && s.cfg.APIHash != "" && s.cfg.SessionString != "" {
			r := catalog.TelegramReceipt{
				BotID:     s.BotID(),
				UpdateID:  u.ID,
				ChatID:    m.Chat.ID,
				MessageID: m.ID,
				SenderID:  m.From.ID,
				Response:  "__ignore__",
			}
			if err := s.cat.AcceptTelegramUpdateWithTags(ctx, r, nil, "", "", s.cfg.MaxPendingJobs, nil); err != nil {
				return err
			}
			go s.runFindCommand(m.Chat.ID, m.ID, m.From.ID, query, mode)
			return nil
		}
	}
	if m := u.Message; m != nil && m.MediaGroupID != "" && m.Chat.Type == "private" && s.Allowed(m.From.ID) {
		return s.stageMediaGroup(ctx, u)
	}
	input, err := s.prepareImport(ctx, u)
	if err != nil {
		return err
	}
	err = s.cat.AcceptTelegramUpdateWithTags(ctx, input.Receipt, input.Source, input.ID, input.Title, s.cfg.MaxPendingJobs, input.Tags)
	if err == nil {
		s.wakeImportWorker()
	}
	return err
}

func (s *Service) prepareImport(ctx context.Context, u update) (catalog.TelegramImport, error) {
	botID := s.BotID()
	r := catalog.TelegramReceipt{BotID: botID, UpdateID: u.ID, MessageID: -u.ID - 1, Response: "__ignore__"}
	var source *catalog.TelegramSource
	title := ""
	var tags []string
	if m := u.Message; m != nil {
		r.ChatID = m.Chat.ID
		r.MessageID = m.ID
		r.SenderID = m.From.ID
		if m.Chat.Type == "private" {
			command := ""
			if fields := strings.Fields(m.Text); len(fields) > 0 {
				command = strings.Split(fields[0], "@")[0]
			}
			if command == "/"+commandID {
				r.Response = responseUserID
			} else if command == "/"+commandStart || command == "/"+commandHelp {
				r.Response = responseNeedsAccess
				if s.Allowed(m.From.ID) {
					r.Response = responseHelp
				}
			} else if command == "/"+commandStatus {
				r.Response = responseNeedsAccess
				if s.Allowed(m.From.ID) {
					r.Response = responseStatus
				}
			} else if isFind, query, _ := parseFindCommand(m.Text); isFind {
				r.Response = responseNeedsAccess
				if s.Allowed(m.From.ID) {
					if query == "" {
						r.Response = responseFindUsage
					} else if !s.cfg.UserClientEnabled || s.cfg.APIID == "" || s.cfg.APIHash == "" || s.cfg.SessionString == "" {
						r.Response = "请先在网站后台 -> Telegram 配置并启用 MTProto 客户端后再使用跨频道搜片"
					} else {
						r.Response = "__ignore__"
					}
				}
			} else if s.Allowed(m.From.ID) {
				r.Response = responseUnsupported
				file := videoMedia(m)
				isPhoto := false
				if file == nil {
					file = photoMedia(m)
					isPhoto = file != nil
				}
				forwardedFile := file != nil && (m.ForwardOrigin != nil || m.ForwardFromChat != nil)
				allText := strings.TrimSpace(m.Text + " " + m.Caption)
				if link, found := ytdlp.ExtractPlatformLink(allText); found && !forwardedFile {
					uniqueID := link.Prefix + link.ID
					if existingID, err := s.cat.TelegramVideoID(ctx, botID, uniqueID); err == nil && existingID != "" {
						dupLabel := "视频"
						if link.Platform == "X" {
							dupLabel = "帖子"
						}
						r.Response = fmt.Sprintf("✅ 这个 %s %s已经转存过", link.Platform, dupLabel)
					} else {
						r.Response = ""
						source = &catalog.TelegramSource{
							BotID:    botID,
							SenderID: m.From.ID,
							FileID:   uniqueID,
							UniqueID: uniqueID,
							FileName: link.URL,
							Size:     0,
							MIME:     "video/mp4",
						}
						title = link.Platform + "-" + link.ID
						tags = append([]string{link.Platform}, ytdlp.ExtractHashtags(allText)...)
					}
				} else if channel, msgID, isChannel := extractForwardChannelPost(m); isChannel && s.cfg.UserClientEnabled && !forwardedFile {
					channelSlug := channel
					url := fmt.Sprintf("https://t.me/%s/%d", channel, msgID)
					uniqueID := fmt.Sprintf("tg:%s_%d", channel, msgID)
					if strings.HasPrefix(channel, "-100") {
						rawID := strings.TrimPrefix(channel, "-100")
						channelSlug = "c_" + rawID
						url = fmt.Sprintf("https://t.me/c/%s/%d", rawID, msgID)
						uniqueID = fmt.Sprintf("tg:c_%s_%d", rawID, msgID)
					}
					if existingID, err := s.cat.TelegramVideoID(ctx, botID, uniqueID); err == nil && existingID != "" {
						r.Response = "✅ 这个 Telegram 频道帖子已经转存过"
					} else {
						r.Response = ""
						source = &catalog.TelegramSource{
							BotID:    botID,
							SenderID: m.From.ID,
							FileID:   uniqueID,
							UniqueID: uniqueID,
							FileName: url,
							Size:     0,
							MIME:     "video/mp4",
						}
						postTitle := videoTitle(m.Caption, "", m.Date)
						if postTitle == "" {
							postTitle = "Telegram-" + channelSlug + "-" + strconv.FormatInt(msgID, 10)
						}
						title = postTitle
						tags = append([]string{"Telegram"}, ytdlp.ExtractHashtags(m.Caption)...)
					}
				} else if file != nil {
					r.Response = ""
					if file.FileID == "" || file.UniqueID == "" {
						r.Response = "文件信息不完整，请重新发送"
					} else if !isPhoto && file.Size <= 0 {
						r.Response = "无法确认视频大小，已拒绝下载，请重新发送视频"
					} else if file.Size > 0 && s.cfg.MaxFileSizeBytes > 0 && file.Size > s.cfg.MaxFileSizeBytes {
						r.Response = "文件超过配置的单文件大小限制"
					} else {
						source = &catalog.TelegramSource{
							BotID:    botID,
							SenderID: m.From.ID,
							FileID:   file.FileID,
							UniqueID: file.UniqueID,
							FileName: file.Name,
							Size:     file.Size,
							MIME:     file.MIME,
						}
						title = videoTitle(m.Caption, file.Name, m.Date)
						if isPhoto {
							tags = append([]string{"图片"}, ytdlp.ExtractHashtags(m.Caption)...)
						} else {
							tags = ytdlp.ExtractHashtags(m.Caption)
						}
						if err := s.invalidateMissingVideo(ctx, botID, file.UniqueID); err != nil {
							return catalog.TelegramImport{}, err
						}
					}
				}
			}
		}
	}
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return catalog.TelegramImport{}, err
	}
	return catalog.TelegramImport{Receipt: r, Source: source, ID: "tg-" + hex.EncodeToString(random[:]), Title: title, Tags: tags}, nil
}

func (s *Service) wakeImportWorker() {
	s.mu.RLock()
	wake := s.wakeImports
	s.mu.RUnlock()
	if wake != nil {
		wake()
	}
}
func (s *Service) invalidateMissingVideo(ctx context.Context, botID int64, unique string) error {
	id, err := s.cat.TelegramVideoID(ctx, botID, unique)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if id == "" {
		return nil
	}
	v, err := s.cat.GetVideo(ctx, id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && v != nil && v.DriveID == telegramstorage.DriveID {
		info, e := telegramstorage.New(s.cat, func() string { return s.cfg.LocalFilesRoot }).Stat(ctx, v.FileID)
		if e == nil && info.Size > 0 {
			return nil
		}
		return s.cat.InvalidateMissingTelegramVideo(ctx, botID, unique)
	}
	if err == nil && v != nil && v.DriveID != "local-upload" {
		return nil
	}
	if err == nil && v != nil && filepath.Base(v.FileID) == v.FileID {
		info, e := os.Stat(filepath.Join(s.uploadDir, v.FileID))
		if e == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return nil
		}
	}
	return s.cat.InvalidateMissingTelegramVideo(ctx, botID, unique)
}
func isVideoDocument(m media) bool {
	if strings.HasPrefix(strings.ToLower(m.MIME), "video/") {
		return true
	}
	switch strings.ToLower(filepath.Ext(m.Name)) {
	case ".mp4", ".mkv", ".webm", ".mov", ".avi":
		return true
	}
	return false
}
func isImageDocument(m media) bool {
	if strings.HasPrefix(strings.ToLower(m.MIME), "image/") {
		return true
	}
	switch strings.ToLower(filepath.Ext(m.Name)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".bmp":
		return true
	}
	return false
}
func videoMedia(m *message) *media {
	if m.Video != nil {
		return m.Video
	}
	if m.Document != nil && isVideoDocument(*m.Document) {
		return m.Document
	}
	return nil
}
func photoMedia(m *message) *media {
	if len(m.Photo) > 0 {
		p := m.Photo[len(m.Photo)-1]
		if p.Name == "" {
			p.Name = fmt.Sprintf("photo-%d.jpg", m.ID)
		}
		if p.MIME == "" {
			p.MIME = "image/jpeg"
		}
		return &p
	}
	if m.Document != nil && isImageDocument(*m.Document) {
		return m.Document
	}
	return nil
}

func extractForwardChannelPost(m *message) (channel string, msgID int64, isChannel bool) {
	if m == nil {
		return "", 0, false
	}
	// 1. Telegram Bot API 7.0+ forward_origin
	if m.ForwardOrigin != nil {
		if (m.ForwardOrigin.Type == "channel" || m.ForwardOrigin.Type == "chat") && m.ForwardOrigin.Chat != nil && m.ForwardOrigin.MessageID > 0 {
			ch := m.ForwardOrigin.Chat
			if ch.Username != "" {
				return ch.Username, m.ForwardOrigin.MessageID, true
			}
			return strconv.FormatInt(ch.ID, 10), m.ForwardOrigin.MessageID, true
		}
	}
	// 2. Legacy forward_from_chat
	if m.ForwardFromChat != nil && m.ForwardFromMessageID > 0 {
		ch := m.ForwardFromChat
		if ch.Username != "" {
			return ch.Username, m.ForwardFromMessageID, true
		}
		return strconv.FormatInt(ch.ID, 10), m.ForwardFromMessageID, true
	}
	return "", 0, false
}
func videoTitle(caption, name string, timestamp int64) string {
	return videoTitleWithSuffix(caption, name, timestamp, "")
}

func videoTitleWithSuffix(caption, name string, timestamp int64, suffix string) string {
	title := ""
	for _, line := range strings.Split(caption, "\n") {
		if strings.TrimSpace(line) != "" {
			title = strings.TrimSpace(line)
			break
		}
	}
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(strings.ReplaceAll(name, `\`, "/")), filepath.Ext(name))
	}
	title = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|`, r) {
			return ' '
		}
		return r
	}, title)
	title = strings.Trim(strings.Join(strings.Fields(title), " "), ". ")
	for len(title)+len(suffix) > 120 {
		rs := []rune(title)
		title = string(rs[:len(rs)-1])
	}
	if title == "" || title == "." {
		title = strconv.FormatInt(timestamp, 10)
	}
	title = strings.TrimSpace(title) + suffix
	if videoname.ValidateUploadTitle(title, ".webm") != nil {
		title = strconv.FormatInt(timestamp, 10) + suffix
	}
	return title
}
