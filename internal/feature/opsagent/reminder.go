package opsagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/wafflestudio/dicoco/internal/harness"
)

const (
	remindersKey  = "ops/reminders"
	reminderTick  = 30 * time.Second
	maxReminders  = 50
	reminderAhead = 366 * 24 * time.Hour
	// reminderRetry is how long after its time an unsendable reminder is kept.
	reminderRetry = 24 * time.Hour
	reminderInput = "2006-01-02 15:04"
)

// reminder is something a person asked to be told about later.
type reminder struct {
	ID int       `json:"id"`
	At time.Time `json:"at"`
	// Guild is empty for a reminder asked for in a DM.
	Guild   string `json:"guild,omitempty"`
	Channel string `json:"channel"`
	// Message is the request, which the reminder replies to.
	Message string `json:"message"`
	User    string `json:"user"`
	Text    string `json:"text"`
}

// delivery is a reminder whose time has come. While busy it belongs to the
// worker of its room.
type delivery struct {
	reminder
	busy bool
	// plain skips the model after a failed attempt.
	plain bool
	sent  bool
}

type reminders struct {
	mu     sync.Mutex
	store  Store
	loaded bool
	items  []reminder
	active map[int]*delivery
}

// load must succeed before anything is saved, as in memory.
func (q *reminders) load(ctx context.Context) error {
	if q.loaded {
		return nil
	}
	data, err := q.store.Get(ctx, remindersKey)
	if err != nil {
		return fmt.Errorf("예약 저장소를 읽지 못했습니다: %w", err)
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &q.items); err != nil {
			return fmt.Errorf("저장된 예약을 해석하지 못했습니다: %w", err)
		}
	}
	q.active, q.loaded = make(map[int]*delivery), true
	return nil
}

func (q *reminders) save(ctx context.Context, items []reminder) error {
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}
	if err := q.store.Put(ctx, remindersKey, data); err != nil {
		return fmt.Errorf("예약을 저장하지 못했습니다: %w", err)
	}
	q.items = items
	return nil
}

func (q *reminders) add(ctx context.Context, item reminder) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.load(ctx); err != nil {
		return 0, err
	}
	if len(q.items) >= maxReminders {
		return 0, fmt.Errorf("예약이 %d개로 가득 찼습니다", maxReminders)
	}
	item.ID = 1
	for _, other := range q.items {
		item.ID = max(item.ID, other.ID+1)
	}
	return item.ID, q.save(ctx, append(slices.Clone(q.items), item))
}

func (q *reminders) list(ctx context.Context) ([]reminder, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.load(ctx); err != nil {
		return nil, err
	}
	items := slices.Clone(q.items)
	slices.SortFunc(items, func(a, b reminder) int { return a.At.Compare(b.At) })
	return items, nil
}

func (q *reminders) remove(ctx context.Context, item reminder) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.drop(ctx, item)
}

// drop compares whole reminders because an ID can be used again. q.mu must be held.
func (q *reminders) drop(ctx context.Context, item reminder) error {
	i := slices.Index(q.items, item)
	if i >= 0 {
		if err := q.save(ctx, slices.Delete(slices.Clone(q.items), i, i+1)); err != nil {
			return err
		}
	}
	if d := q.active[item.ID]; d != nil && d.reminder == item {
		delete(q.active, item.ID)
	}
	return nil
}

// due claims the reminders to deliver now.
func (q *reminders) due(ctx context.Context, now time.Time, dmOnly bool) ([]*delivery, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := q.load(ctx); err != nil {
		return nil, err
	}
	var ready []*delivery
	for _, item := range slices.Clone(q.items) {
		if item.At.After(now) || (dmOnly && item.Guild != "") {
			continue
		}
		d := q.active[item.ID]
		if d == nil {
			d = &delivery{reminder: item}
			q.active[item.ID] = d
		}
		switch {
		case d.busy:
		case d.sent:
			// Only removing it from the store had failed.
			if err := q.drop(ctx, item); err != nil {
				log.Printf("[opsagent] remove a sent reminder: %v", err)
			}
		default:
			d.busy = true
			ready = append(ready, d)
		}
	}
	return ready, nil
}

// finish releases a delivery. One that was not sent is tried again without the model.
func (q *reminders) finish(ctx context.Context, d *delivery, now time.Time) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	d.busy, d.plain = false, true
	if d.sent || now.Sub(d.At) > reminderRetry {
		return q.drop(ctx, d.reminder)
	}
	return nil
}

// watchReminders checks for due reminders until the handler stops.
func (h *Handler) watchReminders(botID func() string) {
	ticker := time.NewTicker(reminderTick)
	defer ticker.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-ticker.C:
			if id := botID(); id != "" {
				h.remindDue(id)
			}
		}
	}
}

func (h *Handler) remindDue(botID string) {
	ctx, cancel := context.WithTimeout(h.ctx, 20*time.Second)
	defer cancel()
	ready, err := h.reminders.due(ctx, h.now(), h.DMOnly)
	if err != nil {
		log.Printf("[opsagent] check reminders: %v", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ctx.Err() != nil {
		return
	}
	for _, d := range ready {
		r := h.room(d.Channel, d.Guild, botID)
		r.due = append(r.due, d)
		select {
		case r.wake <- struct{}{}:
		default:
		}
		h.start(r)
	}
}

// deliver lets the agent word the reminder and falls back to the saved text.
func (h *Handler) deliver(r *room, d *delivery) {
	if !d.plain {
		h.turn(r, d)
	}
	if h.ctx.Err() == nil && !d.sent {
		ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
		err := h.remindNow(ctx, r, d, "부탁하신 알림이에요: "+d.Text)
		cancel()
		if err != nil {
			log.Printf("[opsagent] send reminder channel=%s: %v", r.id, err)
		}
	}
	// A sent reminder must be removed even while shutting down.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(h.ctx), 10*time.Second)
	defer cancel()
	if err := h.reminders.finish(ctx, d, h.now()); err != nil {
		log.Printf("[opsagent] finish reminder: %v", err)
	}
}

// remindNow replies to the request and pings only the person who made it.
func (h *Handler) remindNow(ctx context.Context, r *room, d *delivery, text string) error {
	ping := "<@" + d.User + ">"
	text = strings.TrimSpace(strings.NewReplacer(ping, "", "<@!"+d.User+">", "").Replace(text))
	first, err := h.post(ctx, r, ping+" "+text, d.Message, d.User)
	d.sent = first != ""
	return err
}

// describe tells the model that a reminder is due.
func (h *Handler) describe(ctx context.Context, r *room, d *delivery) string {
	request := "(지워졌거나 읽을 수 없음)"
	if m, err := h.discord.ChannelMessage(d.Channel, d.Message, discordgo.WithContext(ctx)); err != nil {
		log.Printf("[opsagent] read the reminder request: %v", err)
	} else if m != nil && m.Author != nil {
		request = renderMessage(m, r.botID)
	}
	return fmt.Sprintf("현재 시각: %s\n[시스템] %s에 알려 달라고 부탁받은 시간입니다.\n부탁한 메시지: %s\n알릴 내용: %s\n지금 상황을 보고 say로 짧게 한 번 알려 주세요. 부탁한 메시지에 답장으로 달리고 그 사람은 자동으로 태그됩니다. 이미 끝난 일로 보이면 그렇다고 말하세요.\n",
		stamp(h.now()), stamp(d.At), request, d.Text)
}

func (t *turn) remind() harness.Tool {
	return serial(define("remind", "Schedule one reminder in this conversation, when a person who called you asks to be told something later. At that time you reply to their message and they are pinged.",
		`"at":{"type":"string","description":"Korean time as YYYY-MM-DD HH:MM. Use 10:00 if they gave no time."},
		"text":{"type":"string","description":"What to remind them of, in one self-contained Korean sentence"},
		"message_id":{"type":"string","description":"ID of the message that asked"}`, `"at","text","message_id"`,
		func(ctx context.Context, a struct {
			At        string `json:"at"`
			Text      string `json:"text"`
			MessageID string `json:"message_id"`
		}) (string, error) {
			id := strings.TrimPrefix(strings.TrimSpace(a.MessageID), "#")
			user := t.calls[id]
			if user == "" {
				return "", errors.New("알림은 나를 직접 부른 메시지로만 예약할 수 있습니다. message_id에 그 메시지의 ID를 넣으세요")
			}
			at, err := time.ParseInLocation(reminderInput, strings.TrimSpace(a.At), kst)
			if err != nil {
				return "", errors.New("at은 2026-01-02 10:00 형식이어야 합니다")
			}
			if wait := at.Sub(t.h.now()); wait <= 0 || wait > reminderAhead {
				return "", fmt.Errorf("%s은 지난 시간이거나 1년보다 뒤입니다. 현재 시각은 %s입니다", stamp(at), stamp(t.h.now()))
			}
			text := clip(strings.Join(strings.Fields(a.Text), " "), maxNoteRunes)
			if text == "" {
				return "", errors.New("알릴 내용이 없습니다")
			}
			guild := t.r.guildID
			if t.r.dm {
				guild = ""
			}
			number, err := t.h.reminders.add(ctx, reminder{At: at.UTC(), Guild: guild, Channel: t.r.id, Message: id, User: user, Text: text})
			if err != nil {
				return "", err
			}
			result := fmt.Sprintf("%d번으로 예약했습니다: %s. 잘못 알아들었으면 바로 보이도록 날짜, 요일, 시각을 그대로 말해 주세요.", number, stamp(at))
			if t.h.forgetful {
				result += " 저장소가 연결되지 않아 봇이 재시작하면 사라진다는 점도 알리세요."
			}
			return result, nil
		}))
}

func (t *turn) listReminders() harness.Tool {
	return serial(define("reminders", "List scheduled reminders, or cancel one.",
		`"cancel":{"type":"integer","description":"Number of the reminder to cancel, when a person who called you asks for it"}`, "",
		func(ctx context.Context, a struct {
			Cancel int `json:"cancel"`
		}) (string, error) {
			items, err := t.h.reminders.list(ctx)
			if err != nil {
				return "", err
			}
			if !t.r.dm {
				// What was asked for in a DM stays there.
				items = slices.DeleteFunc(items, func(item reminder) bool { return item.Guild == "" })
			}
			if a.Cancel != 0 {
				if !t.called {
					return "", errors.New("예약은 나를 직접 불러 요청했을 때만 취소할 수 있습니다")
				}
				i := slices.IndexFunc(items, func(item reminder) bool { return item.ID == a.Cancel })
				if i < 0 {
					return "", fmt.Errorf("%d번 예약이 없습니다", a.Cancel)
				}
				if err := t.h.reminders.remove(ctx, items[i]); err != nil {
					return "", err
				}
				return "취소했습니다: " + items[i].Text, nil
			}
			if len(items) == 0 {
				return "예약이 없습니다.", nil
			}
			var s strings.Builder
			for _, item := range items {
				fmt.Fprintf(&s, "- %d번, %s, 채널 %s: %s\n", item.ID, stamp(item.At), item.Channel, item.Text)
			}
			return s.String(), nil
		}))
}
