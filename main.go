package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"
)

const dataFile = "support_data.json"

// Bangladesh Standard Time (BST), UTC+06:00. The time/tzdata import
// embeds the IANA timezone database so Asia/Dhaka works on minimal hosts.
var bangladeshLocation = func() *time.Location {
	loc, err := time.LoadLocation("Asia/Dhaka")
	if err != nil {
		return time.FixedZone("BST", 6*60*60)
	}
	return loc
}()

func init() {
	// Make default Go timestamps and log timestamps use Bangladesh time.
	time.Local = bangladeshLocation
}

func bangladeshTime(t time.Time) time.Time {
	return t.In(bangladeshLocation)
}

const welcomeMessage = `👋 Welcome to ⒹⓇ support.

স্বাগতম আমাদের Official Support Center-এ।

আপনার যেকোনো সমস্যা, অভিযোগ অথবা সহযোগিতার জন্য আমরা এখানে আছি।

💬 HOW CAN WE HELP YOU?

• Account সংক্রান্ত সমস্যা
• Payment ও Transaction সমস্যা
• Technical Issue
• অন্যান্য যেকোনো প্রশ্ন বা অভিযোগ

📩 HOW TO CONTACT US?

আপনার সমস্যাটি বিস্তারিত লিখে অথবা ছবি, ভিডিও, Audio ও Document সহ এই Bot-এ পাঠিয়ে দিন।

⚠️ Voice Message গ্রহণ করা হয় না। অনুগ্রহ করে Text অথবা অন্য কোনো সমর্থিত মাধ্যমে যোগাযোগ করুন।

আমাদের Admin আপনার মেসেজটি পর্যালোচনা করে সরাসরি আপনাকে Reply দেবেন।

🛡 YOUR SUPPORT MATTERS TO US!

আপনার সহযোগিতা ও ধৈর্যের জন্য ধন্যবাদ। আমরা যথাসাধ্য দ্রুত আপনাকে সাহায্য করার চেষ্টা করব।

— Best Regards,
ⒹⓇ ADMIN`

type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type User struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

type Message struct {
	MessageID      int64           `json:"message_id"`
	Chat           Chat            `json:"chat"`
	From           *User           `json:"from"`
	Text           string          `json:"text"`
	Caption        string          `json:"caption"`
	ReplyToMessage *Message        `json:"reply_to_message"`
	Photo          json.RawMessage `json:"photo"`
	Video          json.RawMessage `json:"video"`
	Animation      json.RawMessage `json:"animation"`
	Document       json.RawMessage `json:"document"`
	Audio          json.RawMessage `json:"audio"`
	Voice          json.RawMessage `json:"voice"`
	VideoNote      json.RawMessage `json:"video_note"`
	Sticker        json.RawMessage `json:"sticker"`
	Contact        json.RawMessage `json:"contact"`
	Location       json.RawMessage `json:"location"`
	Venue          json.RawMessage `json:"venue"`
	Poll           json.RawMessage `json:"poll"`
	Dice           json.RawMessage `json:"dice"`
}

type Update struct {
	UpdateID int64    `json:"update_id"`
	Message  *Message `json:"message"`
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
}

type sentMessage struct {
	MessageID int64 `json:"message_id"`
}

type userRecord struct {
	ChatID    int64  `json:"chat_id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
	JoinedAt  int64  `json:"joined_at"`
	LastSeen  int64  `json:"last_seen"`
}

type ticketRecord struct {
	TicketID     string `json:"ticket_id"`
	UserID       int64  `json:"user_id"`
	Status       string `json:"status"` // open or closed
	CreatedAt    int64  `json:"created_at"`
	UpdatedAt    int64  `json:"updated_at"`
	ClosedAt     int64  `json:"closed_at,omitempty"`
	MessageCount int    `json:"message_count"`
}

type replyMapping struct {
	UserID   int64  `json:"user_id"`
	TicketID string `json:"ticket_id"`
}

type replyHistoryRecord struct {
	UserID         int64  `json:"user_id"`
	TicketID       string `json:"ticket_id"`
	AdminMessageID int64  `json:"admin_message_id"`
	DeliveredAt    int64  `json:"delivered_at"`
	ContentType    string `json:"content_type"`
	ContentPreview string `json:"content_preview,omitempty"`
}

type database struct {
	Users         map[string]userRecord   `json:"users"`
	Banned        map[string]bool         `json:"banned"`
	ReplyMap      map[string]int64        `json:"reply_map"` // legacy mapping compatibility
	ReplyTickets  map[string]replyMapping `json:"reply_tickets"`
	Tickets       map[string]ticketRecord `json:"tickets"`        // current ticket per user (legacy/current pointer)
	TicketRecords map[string]ticketRecord `json:"ticket_records"` // all tickets indexed by ticket ID
	TicketSeq     int64                   `json:"ticket_seq"`
	ReplyHistory  []replyHistoryRecord    `json:"reply_history"`
}

type Bot struct {
	token   string
	adminID int64
	client  *http.Client

	mu sync.Mutex
	db database
}

func newBot(token string, adminID int64) (*Bot, error) {
	b := &Bot{
		token:   token,
		adminID: adminID,
		client:  &http.Client{Timeout: 40 * time.Second},
		db: database{
			Users:         make(map[string]userRecord),
			Banned:        make(map[string]bool),
			ReplyMap:      make(map[string]int64),
			ReplyTickets:  make(map[string]replyMapping),
			Tickets:       make(map[string]ticketRecord),
			TicketRecords: make(map[string]ticketRecord),
			ReplyHistory:  make([]replyHistoryRecord, 0),
		},
	}
	if err := b.loadDatabase(); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *Bot) loadDatabase() error {
	data, err := os.ReadFile(dataFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", dataFile, err)
	}
	if err == nil {
		if err := json.Unmarshal(data, &b.db); err != nil {
			return fmt.Errorf("parse %s: %w; back up or repair the file before restarting", dataFile, err)
		}
	}
	if b.db.Users == nil {
		b.db.Users = make(map[string]userRecord)
	}
	if b.db.Banned == nil {
		b.db.Banned = make(map[string]bool)
	}
	if b.db.ReplyMap == nil {
		b.db.ReplyMap = make(map[string]int64)
	}
	if b.db.ReplyTickets == nil {
		b.db.ReplyTickets = make(map[string]replyMapping)
	}
	if b.db.Tickets == nil {
		b.db.Tickets = make(map[string]ticketRecord)
	}
	if b.db.TicketRecords == nil {
		b.db.TicketRecords = make(map[string]ticketRecord)
	}
	// Migrate existing current-ticket records into the searchable ticket archive.
	for _, ticket := range b.db.Tickets {
		if ticket.TicketID != "" {
			if _, exists := b.db.TicketRecords[ticket.TicketID]; !exists {
				b.db.TicketRecords[ticket.TicketID] = ticket
			}
		}
	}
	if b.db.ReplyHistory == nil {
		b.db.ReplyHistory = make([]replyHistoryRecord, 0)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.saveDatabaseLocked()
}

// saveDatabaseLocked must only be called while b.mu is held.
func (b *Bot) saveDatabaseLocked() error {
	data, err := json.MarshalIndent(b.db, "", "  ")
	if err != nil {
		return err
	}
	tmp := dataFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, dataFile); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (b *Bot) call(method string, payload any, result any) error {
	endpoint := fmt.Sprintf("https://api.telegram.org/bot%s/%s", b.token, method)
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s request: %w", method, err)
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create %s request: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("call %s: %w", method, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read %s response: %w", method, err)
	}
	var api apiResponse
	if err := json.Unmarshal(respBody, &api); err != nil {
		return fmt.Errorf("decode %s response (HTTP %d): %w", method, resp.StatusCode, err)
	}
	if resp.StatusCode != http.StatusOK || !api.OK {
		return fmt.Errorf("Telegram %s failed (HTTP %d): %s", method, resp.StatusCode, api.Description)
	}
	if result != nil && len(api.Result) > 0 {
		if err := json.Unmarshal(api.Result, result); err != nil {
			return fmt.Errorf("decode %s result: %w", method, err)
		}
	}
	return nil
}

func (b *Bot) sendMessage(chatID int64, text string) error {
	err := b.call("sendMessage", map[string]any{"chat_id": chatID, "text": text}, nil)
	if err != nil {
		log.Printf("SEND MESSAGE FAILED | chat_id=%d | %v", chatID, err)
		return err
	}
	log.Printf("MESSAGE SENT | chat_id=%d", chatID)
	return nil
}

// sendHTMLMessage sends Telegram HTML-formatted text. Dynamic values must be escaped.
func (b *Bot) sendHTMLMessage(chatID int64, text string) error {
	err := b.call("sendMessage", map[string]any{
		"chat_id": chatID, "text": text, "parse_mode": "HTML",
		"disable_web_page_preview": true,
	}, nil)
	if err != nil {
		log.Printf("SEND HTML MESSAGE FAILED | chat_id=%d | %v", chatID, err)
		return err
	}
	log.Printf("HTML MESSAGE SENT | chat_id=%d", chatID)
	return nil
}

func codeText(value string) string {
	return "<code>" + html.EscapeString(value) + "</code>"
}

func (b *Bot) registerUser(msg *Message) error {
	if msg.From == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	key := strconv.FormatInt(msg.Chat.ID, 10)
	old, exists := b.db.Users[key]
	joinedAt := time.Now().Unix()
	if exists && old.JoinedAt != 0 {
		joinedAt = old.JoinedAt
	}
	b.db.Users[key] = userRecord{
		ChatID: msg.Chat.ID, FirstName: msg.From.FirstName, LastName: msg.From.LastName,
		Username: msg.From.Username, JoinedAt: joinedAt, LastSeen: time.Now().Unix(),
	}
	return b.saveDatabaseLocked()
}

func (b *Bot) isBanned(userID int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.db.Banned[strconv.FormatInt(userID, 10)]
}

func (b *Bot) setBan(userID int64, banned bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := strconv.FormatInt(userID, 10)
	if banned {
		b.db.Banned[key] = true
	} else {
		delete(b.db.Banned, key)
	}
	return b.saveDatabaseLocked()
}

func (b *Bot) forwardToAdmin(msg *Message) (string, bool, error) {
	var forwarded sentMessage
	if err := b.call("forwardMessage", map[string]any{
		"chat_id": b.adminID, "from_chat_id": msg.Chat.ID, "message_id": msg.MessageID,
	}, &forwarded); err != nil {
		return "", false, err
	}

	now := bangladeshTime(time.Now())
	userKey := strconv.FormatInt(msg.Chat.ID, 10)
	adminMessageKey := strconv.FormatInt(forwarded.MessageID, 10)
	b.mu.Lock()
	ticket := b.db.Tickets[userKey]
	isNewTicket := ticket.Status != "open"
	if isNewTicket {
		b.db.TicketSeq++
		ticket = ticketRecord{
			TicketID: fmt.Sprintf("DR-%s-%06d", now.Format("060102"), b.db.TicketSeq),
			UserID:   msg.Chat.ID, Status: "open", CreatedAt: now.Unix(), UpdatedAt: now.Unix(),
		}
	}
	ticket.MessageCount++
	ticket.UpdatedAt = now.Unix()
	b.db.Tickets[userKey] = ticket
	b.db.TicketRecords[ticket.TicketID] = ticket
	b.db.ReplyMap[adminMessageKey] = msg.Chat.ID
	b.db.ReplyTickets[adminMessageKey] = replyMapping{UserID: msg.Chat.ID, TicketID: ticket.TicketID}
	err := b.saveDatabaseLocked()
	b.mu.Unlock()
	if err != nil {
		return "", false, fmt.Errorf("forward succeeded but ticket/mapping save failed: %w", err)
	}

	log.Printf("MESSAGE FORWARDED | user_id=%d | ticket=%s | new_ticket=%t | admin_message_id=%d", msg.Chat.ID, ticket.TicketID, isNewTicket, forwarded.MessageID)

	// Send ticket metadata to the admin only once, when a new ticket opens.
	// Every later message in the same open ticket is forwarded without another notice.
	if isNewTicket {
		meta := fmt.Sprintf("🎫 SUPPORT TICKET: %s\n👤 User ID: %s\nℹ️ এই Ticket বন্ধ করতে মূল Forwarded Message-এ Reply করে /close পাঠান।", codeText(ticket.TicketID), codeText(strconv.FormatInt(msg.Chat.ID, 10)))
		if err := b.sendHTMLMessage(b.adminID, meta); err != nil {
			log.Printf("TICKET NOTICE FAILED | ticket=%s | %v", ticket.TicketID, err)
		}
	}

	return ticket.TicketID, isNewTicket, nil
}

func messageContentType(msg *Message) string {
	checks := []struct {
		name string
		raw  json.RawMessage
	}{
		{"photo", msg.Photo}, {"video", msg.Video}, {"animation", msg.Animation},
		{"document", msg.Document}, {"audio", msg.Audio}, {"voice", msg.Voice},
		{"video_note", msg.VideoNote}, {"sticker", msg.Sticker}, {"contact", msg.Contact},
		{"location", msg.Location}, {"venue", msg.Venue}, {"poll", msg.Poll}, {"dice", msg.Dice},
	}
	for _, item := range checks {
		if len(item.raw) > 0 && string(item.raw) != "null" {
			return item.name
		}
	}
	if msg.Text != "" {
		return "text"
	}
	if msg.Caption != "" {
		return "captioned_media"
	}
	return "other"
}

func (b *Bot) sendAdminReply(msg *Message) {
	if msg.ReplyToMessage == nil {
		return
	}
	key := strconv.FormatInt(msg.ReplyToMessage.MessageID, 10)
	b.mu.Lock()
	mapping, exists := b.db.ReplyTickets[key]
	if !exists {
		if oldUserID, oldExists := b.db.ReplyMap[key]; oldExists {
			mapping = replyMapping{UserID: oldUserID}
			if t, ok := b.db.Tickets[strconv.FormatInt(oldUserID, 10)]; ok {
				mapping.TicketID = t.TicketID
			}
			exists = true
		}
	}
	b.mu.Unlock()
	if !exists {
		_ = b.sendMessage(b.adminID, "⚠️ এই মেসেজের User Mapping পাওয়া যায়নি। Admin-এর কাছে আসা মূল Forwarded Message-এ সরাসরি Reply করুন।")
		return
	}
	var copied sentMessage
	err := b.call("copyMessage", map[string]any{
		"chat_id": mapping.UserID, "from_chat_id": b.adminID, "message_id": msg.MessageID,
	}, &copied)
	if err != nil {
		log.Printf("ADMIN REPLY FAILED | user_id=%d | %v", mapping.UserID, err)
		_ = b.sendHTMLMessage(b.adminID, fmt.Sprintf("❌ User %s-কে Reply পাঠানো যায়নি: %s", codeText(strconv.FormatInt(mapping.UserID, 10)), html.EscapeString(err.Error())))
		return
	}

	history := replyHistoryRecord{
		UserID: mapping.UserID, TicketID: mapping.TicketID, AdminMessageID: msg.MessageID,
		DeliveredAt: time.Now().Unix(), ContentType: messageContentType(msg),
		ContentPreview: truncate(strings.TrimSpace(msg.Text+" "+msg.Caption), 180),
	}
	b.mu.Lock()
	b.db.ReplyHistory = append(b.db.ReplyHistory, history)
	if ticket, ok := b.db.Tickets[strconv.FormatInt(mapping.UserID, 10)]; ok && ticket.TicketID == mapping.TicketID {
		ticket.UpdatedAt = time.Now().Unix()
		b.db.Tickets[strconv.FormatInt(mapping.UserID, 10)] = ticket
	}
	saveErr := b.saveDatabaseLocked()
	b.mu.Unlock()
	if saveErr != nil {
		log.Printf("REPLY HISTORY SAVE FAILED: %v", saveErr)
	}
	log.Printf("ADMIN REPLY DELIVERED | user_id=%d | ticket=%s | type=%s | copied_message_id=%d", mapping.UserID, mapping.TicketID, history.ContentType, copied.MessageID)
}

func truncate(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

func parseCommand(text string) (string, []string) {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return "", nil
	}
	command := strings.SplitN(fields[0], "@", 2)[0]
	return strings.ToLower(command), fields[1:]
}

func (b *Bot) handleAdminCommand(msg *Message) bool {
	command, args := parseCommand(msg.Text)
	if command == "" {
		return false
	}
	switch command {
	case "/help":
		_ = b.sendMessage(b.adminID, "ⒹⓇ ADMIN PANEL\n\n/ban USER_ID — Ban user\n/unban USER_ID — Unban user\n/users [PAGE] — User list\n/stats — User & ticket statistics\n/info USER_ID — User details\n/history USER_ID — Admin reply history\n/search USER_ID|TICKET_ID — Search user/ticket\n/close — Close ticket (reply to that user's forwarded message)\n/help — Show commands")
		return true
	case "/ban", "/unban":
		if len(args) != 1 {
			_ = b.sendMessage(b.adminID, "ব্যবহার:\n/ban 12345678\n/unban 12345678")
			return true
		}
		id, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil || id <= 0 || id == b.adminID {
			_ = b.sendMessage(b.adminID, "❌ Invalid User ID. নিজের Admin ID ban করা যাবে না।")
			return true
		}
		ban := command == "/ban"
		if err := b.setBan(id, ban); err != nil {
			_ = b.sendMessage(b.adminID, "❌ Database save failed: "+err.Error())
			return true
		}
		if ban {
			_ = b.sendHTMLMessage(b.adminID, fmt.Sprintf("🚫 User %s successfully banned.", codeText(strconv.FormatInt(id, 10))))
		} else {
			_ = b.sendHTMLMessage(b.adminID, fmt.Sprintf("✅ User %s successfully unbanned.", codeText(strconv.FormatInt(id, 10))))
		}
		return true
	case "/users":
		page := 1
		if len(args) > 1 {
			_ = b.sendMessage(b.adminID, "ব্যবহার: /users অথবা /users 2")
			return true
		}
		if len(args) == 1 {
			p, err := strconv.Atoi(args[0])
			if err != nil || p < 1 {
				_ = b.sendMessage(b.adminID, "Page number অবশ্যই 1 বা তার বেশি হতে হবে।")
				return true
			}
			page = p
		}
		b.showUsers(page)
		return true
	case "/stats":
		if len(args) != 0 {
			_ = b.sendMessage(b.adminID, "ব্যবহার: /stats")
			return true
		}
		b.showStats()
		return true
	case "/info":
		if len(args) != 1 {
			_ = b.sendMessage(b.adminID, "ব্যবহার: /info USER_ID")
			return true
		}
		id, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil || id <= 0 {
			_ = b.sendMessage(b.adminID, "❌ Invalid User ID.")
			return true
		}
		b.showUserInfo(id)
		return true
	case "/history":
		if len(args) != 1 {
			_ = b.sendMessage(b.adminID, "ব্যবহার: /history USER_ID")
			return true
		}
		id, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil || id <= 0 {
			_ = b.sendMessage(b.adminID, "❌ Invalid User ID.")
			return true
		}
		b.showReplyHistory(id)
		return true
	case "/search":
		if len(args) != 1 {
			_ = b.sendMessage(b.adminID, "ব্যবহার:\n/search USER_ID\n/search DR-YYMMDD-000001")
			return true
		}
		b.searchAdmin(args[0])
		return true
	case "/close":
		if len(args) != 0 {
			_ = b.sendMessage(b.adminID, "ব্যবহার: মূল Forwarded Message-এ Reply করে শুধু /close পাঠান।")
			return true
		}
		if msg.ReplyToMessage == nil {
			_ = b.sendMessage(b.adminID, "⚠️ যে User-এর Ticket বন্ধ করবেন, তার Forwarded Message-এ Reply করে /close পাঠান।")
			return true
		}
		b.closeTicketForReply(msg.ReplyToMessage.MessageID)
		return true
	}
	return false
}

// searchAdmin accepts either a numeric Telegram user ID or a support ticket token.
func (b *Bot) searchAdmin(query string) {
	query = strings.TrimSpace(query)
	if id, err := strconv.ParseInt(query, 10, 64); err == nil && id > 0 {
		b.showUserInfo(id)
		return
	}
	if strings.HasPrefix(strings.ToUpper(query), "DR-") {
		b.showTicketInfo(strings.ToUpper(query), 0, true)
		return
	}
	_ = b.sendMessage(b.adminID, "❌ Search বুঝতে পারিনি। User ID অথবা Support Ticket Token দিন।\nউদাহরণ: /search 8225900045\n/search DR-261211-000001")
}

// showTicketInfo shows a ticket. requesterID=0 means an admin lookup;
// otherwise the ticket must belong to that user.
func (b *Bot) showTicketInfo(ticketID string, requesterID int64, admin bool) {
	b.mu.Lock()
	var ticket ticketRecord
	found := false
	if candidate, ok := b.db.TicketRecords[ticketID]; ok {
		ticket = candidate
		found = true
	} else {
		for _, candidate := range b.db.Tickets {
			if strings.EqualFold(candidate.TicketID, ticketID) {
				ticket = candidate
				found = true
				break
			}
		}
	}
	var user userRecord
	if found {
		user = b.db.Users[strconv.FormatInt(ticket.UserID, 10)]
	}
	b.mu.Unlock()

	if !found || (!admin && ticket.UserID != requesterID) {
		if admin {
			_ = b.sendMessage(b.adminID, "❌ এই Support Ticket পাওয়া যায়নি।")
		} else {
			_ = b.sendMessage(requesterID, "❌ এই Support Token আপনার Account-এর সঙ্গে মেলেনি অথবা Ticket পাওয়া যায়নি।")
		}
		return
	}

	status := "🟢 OPEN"
	if ticket.Status == "closed" {
		status = "🔒 CLOSED"
	}
	name := strings.TrimSpace(user.FirstName + " " + user.LastName)
	if name == "" {
		name = "Unknown"
	}
	username := "N/A"
	if user.Username != "" {
		username = "@" + user.Username
	}

	text := fmt.Sprintf("🎫 SUPPORT TICKET DETAILS\n\nTicket ID: %s\nStatus: %s\nMessages: %d\nCreated: %s\nLast Updated: %s", codeText(ticket.TicketID), status, ticket.MessageCount, formatTime(ticket.CreatedAt), formatTime(ticket.UpdatedAt))
	chatID := requesterID
	if admin {
		chatID = b.adminID
		text += fmt.Sprintf("\n\n👤 USER DETAILS\nName: %s\nUser ID: %s\nUsername: %s", html.EscapeString(name), codeText(strconv.FormatInt(ticket.UserID, 10)), html.EscapeString(username))
	}
	_ = b.sendHTMLMessage(chatID, text)
}

func (b *Bot) showStats() {
	b.mu.Lock()
	totalUsers := len(b.db.Users)
	bannedUsers := 0
	for userKey := range b.db.Users {
		if b.db.Banned[userKey] {
			bannedUsers++
		}
	}
	openTickets, closedTickets := 0, 0
	ticketSource := b.db.TicketRecords
	if len(ticketSource) == 0 {
		ticketSource = b.db.Tickets
	}
	for _, ticket := range ticketSource {
		if ticket.Status == "open" {
			openTickets++
		} else if ticket.Status == "closed" {
			closedTickets++
		}
	}
	totalReplies := len(b.db.ReplyHistory)
	b.mu.Unlock()
	activeUsers := totalUsers - bannedUsers
	if activeUsers < 0 {
		activeUsers = 0
	}
	text := fmt.Sprintf("📊 ⒹⓇ ADMIN — STATISTICS\n\n👥 Total Users: %d\n🟢 Not Banned Users: %d\n🚫 Banned Users: %d\n\n🎫 Open Tickets: %d\n🔒 Closed Tickets: %d\n\n💬 Admin Replies Delivered: %d", totalUsers, activeUsers, bannedUsers, openTickets, closedTickets, totalReplies)
	_ = b.sendMessage(b.adminID, text)
}

func (b *Bot) showUserInfo(userID int64) {
	key := strconv.FormatInt(userID, 10)
	b.mu.Lock()
	u, exists := b.db.Users[key]
	banned := b.db.Banned[key]
	ticket, hasTicket := b.db.Tickets[key]
	replyCount := 0
	for _, h := range b.db.ReplyHistory {
		if h.UserID == userID {
			replyCount++
		}
	}
	b.mu.Unlock()
	if !exists {
		_ = b.sendHTMLMessage(b.adminID, fmt.Sprintf("❌ User %s database-এ পাওয়া যায়নি।", codeText(strconv.FormatInt(userID, 10))))
		return
	}
	name := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if name == "" {
		name = "Unknown"
	}
	username := "N/A"
	if u.Username != "" {
		username = "@" + u.Username
	}
	status := "🟢 Not Banned"
	if banned {
		status = "🔴 Banned"
	}
	ticketText := "কোনো Ticket নেই"
	if hasTicket {
		ticketText = fmt.Sprintf("%s (%s)\nMessages: %d", codeText(ticket.TicketID), ticket.Status, ticket.MessageCount)
	}
	text := fmt.Sprintf("👤 USER DETAILS\n\nName: %s\nUser ID: %s\nUsername: %s\nStatus: %s\nJoined: %s\nLast Seen: %s\n\n🎫 Current/Last Ticket:\n%s\n\n💬 Admin Replies Delivered: %d", html.EscapeString(name), codeText(strconv.FormatInt(userID, 10)), html.EscapeString(username), status, formatTime(u.JoinedAt), formatTime(u.LastSeen), ticketText, replyCount)
	_ = b.sendHTMLMessage(b.adminID, text)
}

func (b *Bot) showReplyHistory(userID int64) {
	b.mu.Lock()
	history := make([]replyHistoryRecord, 0)
	for _, item := range b.db.ReplyHistory {
		if item.UserID == userID {
			history = append(history, item)
		}
	}
	b.mu.Unlock()
	if len(history) == 0 {
		_ = b.sendMessage(b.adminID, fmt.Sprintf("ℹ️ User %d-এর কোনো সংরক্ষিত Admin Reply History নেই।", userID))
		return
	}
	const limit = 10
	start := 0
	if len(history) > limit {
		start = len(history) - limit
	}
	var out strings.Builder
	fmt.Fprintf(&out, "🧾 ADMIN REPLY HISTORY\nUser ID: %s\nTotal Replies: %d\nShowing latest %d\n\n", codeText(strconv.FormatInt(userID, 10)), len(history), len(history)-start)
	for i := start; i < len(history); i++ {
		h := history[i]
		fmt.Fprintf(&out, "%d. Ticket: %s\nType: %s\nDate: %s", i-start+1, codeText(valueOr(h.TicketID, "Legacy ticket")), html.EscapeString(h.ContentType), formatTime(h.DeliveredAt))
		if h.ContentPreview != "" {
			fmt.Fprintf(&out, "\nContent: %s", html.EscapeString(h.ContentPreview))
		}
		out.WriteString("\n\n")
	}
	_ = b.sendHTMLMessage(b.adminID, strings.TrimSpace(out.String()))
}

// showUserTicketHistory lists only the requesting user's own tickets.
func (b *Bot) showUserTicketHistory(userID int64, page int) {
	b.mu.Lock()
	byID := make(map[string]ticketRecord)
	for id, ticket := range b.db.TicketRecords {
		if ticket.UserID == userID {
			byID[id] = ticket
		}
	}
	// Include the current ticket for databases created by older versions.
	if current, ok := b.db.Tickets[strconv.FormatInt(userID, 10)]; ok && current.TicketID != "" {
		byID[current.TicketID] = current
	}
	b.mu.Unlock()

	tickets := make([]ticketRecord, 0, len(byID))
	for _, ticket := range byID {
		tickets = append(tickets, ticket)
	}
	sort.Slice(tickets, func(i, j int) bool { return tickets[i].CreatedAt > tickets[j].CreatedAt })

	const perPage = 10
	total := len(tickets)
	totalPages := (total + perPage - 1) / perPage
	if totalPages == 0 {
		_ = b.sendMessage(userID, "📂 আপনার এখনো কোনো Support Ticket নেই।\nসমস্যা জানাতে এখানে মেসেজ পাঠান।")
		return
	}
	if page < 1 || page > totalPages {
		_ = b.sendMessage(userID, fmt.Sprintf("❌ এই Page নেই। মোট Page: %d", totalPages))
		return
	}
	start := (page - 1) * perPage
	end := start + perPage
	if end > total {
		end = total
	}

	var out strings.Builder
	fmt.Fprintf(&out, "🎫 <b>YOUR SUPPORT TICKET HISTORY</b>\nTotal Tickets: %d\nPage: %d/%d\n\n", total, page, totalPages)
	for i := start; i < end; i++ {
		t := tickets[i]
		status := "🟢 OPEN"
		if t.Status == "closed" {
			status = "🔒 CLOSED"
		}
		fmt.Fprintf(&out, "%d. Ticket: %s\nStatus: %s\nMessages: %d\nCreated: %s\n\n", i+1, codeText(t.TicketID), status, t.MessageCount, formatTime(t.CreatedAt))
	}
	if page < totalPages {
		fmt.Fprintf(&out, "পরের Page দেখতে: <code>/history %d</code>", page+1)
	}
	_ = b.sendHTMLMessage(userID, strings.TrimSpace(out.String()))
}

func (b *Bot) closeTicketForReply(adminForwardedMessageID int64) {
	key := strconv.FormatInt(adminForwardedMessageID, 10)
	b.mu.Lock()
	mapping, exists := b.db.ReplyTickets[key]
	if !exists {
		if userID, ok := b.db.ReplyMap[key]; ok {
			mapping = replyMapping{UserID: userID}
			if t, found := b.db.Tickets[strconv.FormatInt(userID, 10)]; found {
				mapping.TicketID = t.TicketID
			}
			exists = true
		}
	}
	if !exists {
		b.mu.Unlock()
		_ = b.sendMessage(b.adminID, "❌ এই Forwarded Message-এর User Mapping পাওয়া যায়নি।")
		return
	}
	userKey := strconv.FormatInt(mapping.UserID, 10)
	ticket, ok := b.db.Tickets[userKey]
	if !ok || ticket.Status != "open" || (mapping.TicketID != "" && ticket.TicketID != mapping.TicketID) {
		b.mu.Unlock()
		_ = b.sendMessage(b.adminID, "ℹ️ এই Ticket ইতোমধ্যে বন্ধ, অথবা এটি বর্তমান Open Ticket নয়।")
		return
	}
	ticket.Status = "closed"
	ticket.ClosedAt = time.Now().Unix()
	ticket.UpdatedAt = ticket.ClosedAt
	b.db.Tickets[userKey] = ticket
	b.db.TicketRecords[ticket.TicketID] = ticket
	err := b.saveDatabaseLocked()
	b.mu.Unlock()
	if err != nil {
		_ = b.sendMessage(b.adminID, "❌ Ticket বন্ধ হয়েছে কিন্তু Database save failed: "+err.Error())
		return
	}
	_ = b.sendHTMLMessage(b.adminID, fmt.Sprintf("🔒 Ticket %s successfully closed for User %s.", codeText(ticket.TicketID), codeText(strconv.FormatInt(mapping.UserID, 10))))
	if err := b.sendHTMLMessage(mapping.UserID, fmt.Sprintf("🔒 আপনার Support Ticket %s বন্ধ করা হয়েছে। নতুন কোনো সমস্যা হলে আবার এই Bot-এ মেসেজ পাঠাতে পারেন।\n\n— ⒹⓇ ADMIN", codeText(ticket.TicketID))); err != nil {
		log.Printf("TICKET CLOSE NOTICE FAILED | user_id=%d | %v", mapping.UserID, err)
	}
}

func valueOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func formatTime(unix int64) string {
	if unix <= 0 {
		return "Unknown"
	}
	return time.Unix(unix, 0).In(bangladeshLocation).Format("02 Jan 2006, 03:04 PM MST")
}

func (b *Bot) showUsers(page int) {
	b.mu.Lock()
	users := make([]userRecord, 0, len(b.db.Users))
	for _, user := range b.db.Users {
		users = append(users, user)
	}
	banned := make(map[string]bool, len(b.db.Banned))
	for key, value := range b.db.Banned {
		banned[key] = value
	}
	b.mu.Unlock()
	sort.Slice(users, func(i, j int) bool { return users[i].LastSeen > users[j].LastSeen })
	const perPage = 10
	total := len(users)
	totalPages := (total + perPage - 1) / perPage
	if totalPages == 0 {
		totalPages = 1
	}
	if page > totalPages {
		_ = b.sendMessage(b.adminID, fmt.Sprintf("❌ এই Page নেই। মোট Page: %d", totalPages))
		return
	}
	start := (page - 1) * perPage
	end := start + perPage
	if end > total {
		end = total
	}
	var out strings.Builder
	fmt.Fprintf(&out, "👥 ⒹⓇ ADMIN — USER PANEL\n\nTotal Users: %d\nPage: %d/%d\n\n", total, page, totalPages)
	for i := start; i < end; i++ {
		u := users[i]
		name := strings.TrimSpace(u.FirstName + " " + u.LastName)
		if name == "" {
			name = "Unknown"
		}
		name = truncate(name, 60)
		username := "N/A"
		if u.Username != "" {
			username = "@" + u.Username
		}
		status := "🟢 Active"
		if banned[strconv.FormatInt(u.ChatID, 10)] {
			status = "🔴 Banned"
		}
		fmt.Fprintf(&out, "%d. %s\nID: %s\nUsername: %s\nStatus: %s\n\n", i+1, html.EscapeString(name), codeText(strconv.FormatInt(u.ChatID, 10)), html.EscapeString(username), status)
	}
	if page < totalPages {
		fmt.Fprintf(&out, "পরের Page: /users %d", page+1)
	}
	_ = b.sendHTMLMessage(b.adminID, strings.TrimSpace(out.String()))
}

func (b *Bot) handleUpdate(update Update) {
	msg := update.Message
	if msg == nil {
		return
	}
	log.Printf("UPDATE RECEIVED | chat_id=%d | message_id=%d | text=%q", msg.Chat.ID, msg.MessageID, msg.Text)

	command, args := parseCommand(msg.Text)

	// Admin private chat: welcome, admin commands, ID/token search, and replies.
	if msg.Chat.ID == b.adminID && msg.Chat.Type == "private" {
		if command == "/start" {
			_ = b.sendMessage(msg.Chat.ID, welcomeMessage+"\n\n🛠 Admin Commands দেখতে /help পাঠান।")
			return
		}
		if b.handleAdminCommand(msg) {
			return
		}
		// Admin may paste a user ID or ticket token directly without /search.
		if msg.Text != "" {
			trimmed := strings.TrimSpace(msg.Text)
			if _, err := strconv.ParseInt(trimmed, 10, 64); err == nil || strings.HasPrefix(strings.ToUpper(trimmed), "DR-") {
				b.searchAdmin(trimmed)
				return
			}
		}
		b.sendAdminReply(msg)
		return
	}

	if msg.Chat.Type != "private" {
		return
	}
	if err := b.registerUser(msg); err != nil {
		log.Printf("REGISTER USER FAILED | chat_id=%d | %v", msg.Chat.ID, err)
		_ = b.sendMessage(msg.Chat.ID, "⚠️ আপনার তথ্য সংরক্ষণে সমস্যা হয়েছে। কিছুক্ষণ পর আবার চেষ্টা করুন।")
		return
	}
	if b.isBanned(msg.Chat.ID) {
		_ = b.sendMessage(msg.Chat.ID, "🚫 দুঃখিত! আপনার Support ব্যবহারের অনুমতি বন্ধ করা হয়েছে।")
		return
	}

	// Voice messages from users are not accepted in this support chat.
	// Audio files remain supported; only Telegram voice-note messages are blocked.
	if len(msg.Voice) > 0 && string(msg.Voice) != "null" {
		_ = b.sendMessage(msg.Chat.ID, "⚠️ এই Support Chat-এ Voice Message গ্রহণ করা হয় না। অনুগ্রহ করে আপনার সমস্যাটি Text হিসেবে লিখে পাঠান অথবা ছবি/ভিডিও/Document ব্যবহার করুন।")
		log.Printf("VOICE MESSAGE REJECTED | user_id=%d | message_id=%d", msg.Chat.ID, msg.MessageID)
		return
	}

	if command == "/start" {
		_ = b.sendMessage(msg.Chat.ID, welcomeMessage+"\n\n🎫 আপনার Support Token দেখতে /ticket TOKEN পাঠান।")
		return
	}

	// Users can view only their own ticket history.
	if command == "/history" {
		page := 1
		if len(args) > 1 {
			_ = b.sendMessage(msg.Chat.ID, "ব্যবহার: /history অথবা /history 2")
			return
		}
		if len(args) == 1 {
			p, err := strconv.Atoi(args[0])
			if err != nil || p < 1 {
				_ = b.sendMessage(msg.Chat.ID, "Page number অবশ্যই 1 বা তার বেশি হতে হবে।")
				return
			}
			page = p
		}
		b.showUserTicketHistory(msg.Chat.ID, page)
		return
	}

	// User can search ONLY by their own support ticket token.
	if command == "/ticket" {
		if len(args) != 1 {
			_ = b.sendMessage(msg.Chat.ID, "ব্যবহার: /ticket DR-YYMMDD-000001")
			return
		}
		b.showTicketInfo(strings.ToUpper(args[0]), msg.Chat.ID, false)
		return
	}
	trimmedText := strings.TrimSpace(msg.Text)
	if strings.HasPrefix(strings.ToUpper(trimmedText), "DR-") && !strings.ContainsAny(trimmedText, " \t\n") {
		b.showTicketInfo(strings.ToUpper(trimmedText), msg.Chat.ID, false)
		return
	}

	ticketID, isNewTicket, err := b.forwardToAdmin(msg)
	if err != nil {
		log.Printf("FORWARD FAILED | user_id=%d | %v", msg.Chat.ID, err)
		_ = b.sendMessage(msg.Chat.ID, "❌ আপনার মেসেজ Admin-এর কাছে পাঠানো যায়নি। দয়া করে আবার চেষ্টা করুন।")
		return
	}

	// Show the ticket token only on the first message of a new ticket.
	// Keep confirmations for follow-up messages short and uncluttered.
	if isNewTicket {
		_ = b.sendHTMLMessage(msg.Chat.ID, fmt.Sprintf("✅ আপনার মেসেজ Admin-এর কাছে পৌঁছে গেছে।\n🎫 Ticket ID: %s\nআপনার Ticket-এর অবস্থা জানতে <code>/ticket %s</code> পাঠান।", codeText(ticketID), html.EscapeString(ticketID)))
	} else {
		_ = b.sendMessage(msg.Chat.ID, "✅ আপনার মেসেজটি Admin-এর কাছে পাঠানো হয়েছে।")
	}
}

func (b *Bot) startPolling() {
	var offset int64
	log.Println("Telegram Long Polling Started...")
	for {
		var updates []Update
		err := b.call("getUpdates", map[string]any{
			"offset": offset, "timeout": 30, "allowed_updates": []string{"message"},
		}, &updates)
		if err != nil {
			log.Printf("POLLING ERROR: %v", err)
			time.Sleep(3 * time.Second)
			continue
		}
		for _, update := range updates {
			b.handleUpdate(update)
			if update.UpdateID >= offset {
				offset = update.UpdateID + 1
			}
		}
	}
}

func startWebServer() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ⒹⓇ ADMIN Support Bot is running.\n")
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"online","service":"DR Admin Support Bot"}`)
	})
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	if _, err := strconv.Atoi(port); err != nil {
		return fmt.Errorf("invalid PORT %q", port)
	}
	server := &http.Server{Addr: ":" + port, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Printf("Web Service Running on Port %s", port)
	return server.ListenAndServe()
}

func main() {
	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	adminIDText := strings.TrimSpace(os.Getenv("ADMIN_ID"))
	if token == "" || adminIDText == "" {
		log.Fatal("BOT_TOKEN and ADMIN_ID environment variables are required")
	}
	adminID, err := strconv.ParseInt(adminIDText, 10, 64)
	if err != nil || adminID <= 0 {
		log.Fatal("ADMIN_ID must be a valid positive Telegram user ID")
	}
	bot, err := newBot(token, adminID)
	if err != nil {
		log.Fatalf("Database initialization failed: %v", err)
	}
	var botInfo struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	}
	if err := bot.call("getMe", map[string]any{}, &botInfo); err != nil {
		log.Fatalf("Telegram bot authentication failed: %v", err)
	}
	log.Printf("Authenticated as @%s (bot_id=%d)", botInfo.Username, botInfo.ID)
	if err := bot.call("deleteWebhook", map[string]any{"drop_pending_updates": false}, nil); err != nil {
		log.Fatalf("Could not remove existing webhook: %v", err)
	}
	go func() {
		if err := startWebServer(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Web service failed: %v", err)
		}
	}()
	bot.startPolling()
}
