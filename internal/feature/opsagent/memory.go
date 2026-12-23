package opsagent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Store keeps small values across restarts. Get returns nil for a missing key.
type Store interface {
	Get(context.Context, string) ([]byte, error)
	Put(context.Context, string, []byte) error
}

// volatile is used without a configured store: memory lasts until a restart.
type volatile struct {
	mu     sync.Mutex
	values map[string][]byte
}

func (v *volatile) Get(_ context.Context, key string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.values[key], nil
}

func (v *volatile) Put(_ context.Context, key string, value []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.values == nil {
		v.values = make(map[string][]byte)
	}
	v.values[key] = value
	return nil
}

const (
	memoryKey    = "ops/memory"
	summaryKey   = "ops/summary/"
	maxNotes     = 100
	maxFeedback  = 20
	maxNoteRunes = 400
)

type note struct {
	ID       int    `json:"id"`
	Text     string `json:"text"`
	Date     string `json:"date"`
	Feedback bool   `json:"feedback,omitempty"`
}

// memory is the agent's list of notes, shown in every prompt.
type memory struct {
	mu     sync.Mutex
	store  Store
	loaded bool
	notes  []note
}

// load must succeed before anything is saved, or a temporary read failure
// would replace the stored notes with an empty list.
func (m *memory) load(ctx context.Context) error {
	if m.loaded {
		return nil
	}
	data, err := m.store.Get(ctx, memoryKey)
	if err != nil {
		return fmt.Errorf("기억 저장소를 읽지 못했습니다: %w", err)
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &m.notes); err != nil {
			return fmt.Errorf("저장된 기억을 해석하지 못했습니다: %w", err)
		}
	}
	m.loaded = true
	return nil
}

func (m *memory) save(ctx context.Context, notes []note) error {
	data, err := json.Marshal(notes)
	if err != nil {
		return err
	}
	if err := m.store.Put(ctx, memoryKey, data); err != nil {
		return fmt.Errorf("기억을 저장하지 못했습니다: %w", err)
	}
	m.notes = notes
	return nil
}

func (m *memory) add(ctx context.Context, text string, feedback bool) (int, error) {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return 0, errors.New("기억할 내용이 없습니다")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.load(ctx); err != nil {
		return 0, err
	}
	id, count := 1, 0
	for _, n := range m.notes {
		id = max(id, n.ID+1)
		if n.Feedback == feedback {
			count++
		}
	}
	notes := append([]note(nil), m.notes...)
	if feedback && count >= maxFeedback {
		for i, n := range notes {
			if n.Feedback {
				notes = append(notes[:i], notes[i+1:]...)
				break
			}
		}
	} else if !feedback && count >= maxNotes {
		return 0, errors.New("기억이 가득 찼습니다. 오래되거나 겹치는 항목을 forget으로 지운 뒤 다시 시도하세요")
	}
	notes = append(notes, note{ID: id, Text: clip(text, maxNoteRunes), Date: time.Now().In(kst).Format(time.DateOnly), Feedback: feedback})
	return id, m.save(ctx, notes)
}

func (m *memory) remove(ctx context.Context, id int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.load(ctx); err != nil {
		return err
	}
	for i, n := range m.notes {
		if n.ID == id {
			return m.save(ctx, append(append([]note(nil), m.notes[:i]...), m.notes[i+1:]...))
		}
	}
	return fmt.Errorf("%d번 기억이 없습니다", id)
}

func (m *memory) render(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.load(ctx); err != nil {
		return "", err
	}
	var s strings.Builder
	for _, n := range m.notes {
		kind := ""
		if n.Feedback {
			kind = "[피드백] "
		}
		fmt.Fprintf(&s, "- (%d, %s) %s%s\n", n.ID, n.Date, kind, n.Text)
	}
	return s.String(), nil
}

func clip(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}
