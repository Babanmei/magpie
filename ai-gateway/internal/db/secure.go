package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	magpieCrypto "github.com/Babanmei/magpie/ai-gateway/internal/crypto"
	"github.com/Babanmei/magpie/ai-gateway/internal/llm"
)

var ErrEncryptionRequired = errors.New("未配置会话内容加密主密钥")
var ErrPlaintextContent = errors.New("发现未加密的会话内容，已拒绝读取")
var ErrModelUnavailable = errors.New("模型不存在、已停用或尚未配置 CNY 价格")

func conversationAAD(id, field string) string { return "conversation:" + id + ":" + field }
func messageAAD(id, field string) string      { return "message:" + id + ":" + field }

func (s *Store) encryptText(plain, aad string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if len(s.master) == 0 {
		return "", ErrEncryptionRequired
	}
	return magpieCrypto.Encrypt(s.master, plain, aad)
}

func textValue(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// decryptText 不回退到明文：旧明文只允许在迁移清除后不存在，防止绕过网关读取。
func (s *Store) decryptText(encrypted *string, legacy, aad string) (string, error) {
	if encrypted != nil && *encrypted != "" {
		return magpieCrypto.Decrypt(s.master, *encrypted, aad)
	}
	if legacy != "" {
		return "", ErrPlaintextContent
	}
	return "", nil
}

func (s *Store) encryptJSON(v any, aad string) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	if len(b) == 0 || string(b) == "[]" || string(b) == "null" {
		return "", nil
	}
	return s.encryptText(string(b), aad)
}

func (s *Store) decryptJSON(encrypted *string, legacy []byte, aad string, out any) error {
	if encrypted != nil && *encrypted != "" {
		plain, err := magpieCrypto.Decrypt(s.master, *encrypted, aad)
		if err != nil {
			return err
		}
		return json.Unmarshal([]byte(plain), out)
	}
	if len(legacy) > 0 && string(legacy) != "[]" && string(legacy) != "null" {
		return ErrPlaintextContent
	}
	return nil
}

func nullableEncrypted(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// ---- 加密会话 ----

type Conversation struct {
	ID           string    `json:"id"`
	UserID       string    `json:"user_id"`
	Title        string    `json:"title"`
	Model        string    `json:"model"`
	SystemPrompt string    `json:"system_prompt,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type ConversationPatch struct {
	Title        *string `json:"title" binding:"omitempty,min=1,max=200"`
	Model        *string `json:"model"`
	SystemPrompt *string `json:"system_prompt" binding:"omitempty,max=20000"`
}

type conversationRecord struct {
	id, userID, title, model    string
	titleEnc, system, systemEnc *string
	createdAt, updatedAt        time.Time
}

func (r conversationRecord) plain(s *Store) (Conversation, error) {
	title, err := s.decryptText(r.titleEnc, r.title, conversationAAD(r.id, "title"))
	if err != nil {
		return Conversation{}, err
	}
	system, err := s.decryptText(r.systemEnc, textValue(r.system), conversationAAD(r.id, "system_prompt"))
	if err != nil {
		return Conversation{}, err
	}
	return Conversation{ID: r.id, UserID: r.userID, Title: title, Model: r.model, SystemPrompt: system,
		CreatedAt: r.createdAt, UpdatedAt: r.updatedAt}, nil
}

const conversationCols = `c.id::text, c.user_id::text, c.title, c.title_encrypted, c.model,
	c.system_prompt, c.system_prompt_encrypted, c.created_at, c.updated_at`

func scanConversation(r pgx.Row) (conversationRecord, error) {
	var out conversationRecord
	err := r.Scan(&out.id, &out.userID, &out.title, &out.titleEnc, &out.model, &out.system, &out.systemEnc, &out.createdAt, &out.updatedAt)
	return out, err
}

func (s *Store) Conversations(ctx context.Context, userID string) ([]Conversation, error) {
	rows, err := s.pool.Query(ctx, `select `+conversationCols+` from public.conversations c
		where c.user_id = $1 order by c.updated_at desc limit 200`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Conversation{}
	for rows.Next() {
		r, err := scanConversation(rows)
		if err != nil {
			return nil, err
		}
		c, err := r.plain(s)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) checkConversationModel(ctx context.Context, model string) error {
	var enabled, configured bool
	err := s.pool.QueryRow(ctx, `select is_enabled, pricing_configured from public.model_pricing where model = $1`, model).Scan(&enabled, &configured)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!enabled || !configured)) {
		return ErrModelUnavailable
	}
	return err
}

func (s *Store) CreateConversation(ctx context.Context, userID, model string) (Conversation, error) {
	if err := s.checkConversationModel(ctx, model); err != nil {
		return Conversation{}, err
	}
	id := uuid.NewString()
	title, err := s.encryptText("新对话", conversationAAD(id, "title"))
	if err != nil {
		return Conversation{}, err
	}
	_, err = s.pool.Exec(ctx, `insert into public.conversations
		(id, user_id, model, title, title_encrypted, system_prompt, system_prompt_encrypted)
		values ($1,$2,$3,'',$4,null,null)`, id, userID, model, title)
	if err != nil {
		return Conversation{}, mapErr(err)
	}
	return Conversation{ID: id, UserID: userID, Title: "新对话", Model: model}, nil
}

func (s *Store) UpdateConversation(ctx context.Context, userID, id string, p ConversationPatch) (out Conversation, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select `+conversationCols+` from public.conversations c
			where c.id = $1 and c.user_id = $2 for update`, id, userID)
		if err != nil {
			return err
		}
		if !rows.Next() {
			err := rows.Err()
			rows.Close()
			if err != nil {
				return err
			}
			return ErrNotFound
		}
		r, scanErr := scanConversation(rows)
		rowsErr := rows.Err()
		rows.Close()
		if scanErr != nil {
			return mapErr(scanErr)
		}
		if rowsErr != nil {
			return rowsErr
		}
		current, err := r.plain(s)
		if err != nil {
			return err
		}
		if p.Model != nil {
			var enabled, configured bool
			err = tx.QueryRow(ctx, `select is_enabled, pricing_configured from public.model_pricing where model = $1`, *p.Model).Scan(&enabled, &configured)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!enabled || !configured)) {
				return ErrModelUnavailable
			}
			if err != nil {
				return err
			}
			current.Model = *p.Model
		}
		if p.Title != nil {
			current.Title = *p.Title
		}
		if p.SystemPrompt != nil {
			current.SystemPrompt = *p.SystemPrompt
		}
		title, err := s.encryptText(current.Title, conversationAAD(id, "title"))
		if err != nil {
			return err
		}
		system, err := s.encryptText(current.SystemPrompt, conversationAAD(id, "system_prompt"))
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `update public.conversations set model = $3, title = '', title_encrypted = $4,
			system_prompt = null, system_prompt_encrypted = $5 where id = $1 and user_id = $2`, id, userID, current.Model, title, nullableEncrypted(system)); err != nil {
			return err
		}
		out = current
		return nil
	})
	return out, err
}

// DeleteConversation 删除会话并返回应从 Storage 清理的附件路径。
func (s *Store) DeleteConversation(ctx context.Context, userID, id string) ([]string, error) {
	var paths []string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select name from storage.objects where bucket_id = $1 and left(name, length($2)) = $2`,
			"chat-attachments", userID+"/"+id+"/")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return err
			}
			paths = append(paths, name)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		tag, err := tx.Exec(ctx, `delete from public.conversations where id = $1 and user_id = $2`, id, userID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
	return paths, err
}

// ---- 加密消息 ----

type Message struct {
	ID          string           `json:"id"`
	Role        string           `json:"role"`
	Content     string           `json:"content_text"`
	Model       *string          `json:"model"`
	Status      string           `json:"status"`
	Attachments []llm.Attachment `json:"attachments"`
	ToolCalls   []llm.ToolCall   `json:"tool_calls"`
	ToolResults []llm.ToolResult `json:"tool_results"`
	Seq         int64            `json:"seq"`
	CreatedAt   time.Time        `json:"created_at"`
}

type messageRecord struct {
	id, role, content, model, status             string
	contentEnc                                   *string
	attachments, toolCalls, toolResults          []byte
	attachmentsEnc, toolCallsEnc, toolResultsEnc *string
	seq                                          int64
	createdAt                                    time.Time
}

func (r messageRecord) plain(s *Store) (Message, error) {
	content, err := s.decryptText(r.contentEnc, r.content, messageAAD(r.id, "content"))
	if err != nil {
		return Message{}, err
	}
	m := Message{ID: r.id, Role: r.role, Content: content, Status: r.status, Seq: r.seq, CreatedAt: r.createdAt,
		Attachments: []llm.Attachment{}, ToolCalls: []llm.ToolCall{}, ToolResults: []llm.ToolResult{}}
	if r.model != "" {
		m.Model = &r.model
	}
	if err := s.decryptJSON(r.attachmentsEnc, r.attachments, messageAAD(r.id, "attachments"), &m.Attachments); err != nil {
		return Message{}, err
	}
	if err := s.decryptJSON(r.toolCallsEnc, r.toolCalls, messageAAD(r.id, "tool_calls"), &m.ToolCalls); err != nil {
		return Message{}, err
	}
	if err := s.decryptJSON(r.toolResultsEnc, r.toolResults, messageAAD(r.id, "tool_results"), &m.ToolResults); err != nil {
		return Message{}, err
	}
	return m, nil
}

const messageCols = `m.id::text, m.role, m.content_text, m.content_encrypted, m.attachments, m.attachments_encrypted,
	m.tool_calls, m.tool_calls_encrypted, m.tool_results, m.tool_results_encrypted, coalesce(m.model,''), m.status, m.seq, m.created_at`

func scanMessage(r pgx.Row) (messageRecord, error) {
	var out messageRecord
	err := r.Scan(&out.id, &out.role, &out.content, &out.contentEnc, &out.attachments, &out.attachmentsEnc,
		&out.toolCalls, &out.toolCallsEnc, &out.toolResults, &out.toolResultsEnc, &out.model, &out.status, &out.seq, &out.createdAt)
	return out, err
}

func (s *Store) Messages(ctx context.Context, userID, conversationID string) ([]Message, error) {
	var owned bool
	if err := s.pool.QueryRow(ctx, `select exists(select 1 from public.conversations where id = $1 and user_id = $2)`, conversationID, userID).Scan(&owned); err != nil {
		return nil, err
	}
	if !owned {
		return nil, ErrNotFound
	}
	rows, err := s.pool.Query(ctx, `select `+messageCols+` from public.messages m
		where m.conversation_id = $1 and m.user_id = $2 order by m.seq desc limit 500`, conversationID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		r, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		m, err := r.plain(s)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func (s *Store) OwnsConversation(ctx context.Context, userID, conversationID string) (bool, error) {
	var owned bool
	err := s.pool.QueryRow(ctx, `select exists(select 1 from public.conversations where id = $1 and user_id = $2)`, conversationID, userID).Scan(&owned)
	return owned, err
}

func (s *Store) ConversationRunning(ctx context.Context, userID, conversationID string) (bool, error) {
	var running bool
	err := s.pool.QueryRow(ctx, `select exists(select 1 from public.chat_requests
		where conversation_id = $1 and user_id = $2 and status = 'running' and expires_at > now())`, conversationID, userID).Scan(&running)
	return running, err
}

// EncryptMessageFields 供 BeginChat / FinishChat 在同一事务内生成密文字段。
func (s *Store) EncryptMessageFields(id string, content string, attachments, calls, results any) (contentEnc, attachmentsEnc, callsEnc, resultsEnc string, err error) {
	contentEnc, err = s.encryptText(content, messageAAD(id, "content"))
	if err != nil {
		return
	}
	attachmentsEnc, err = s.encryptJSON(attachments, messageAAD(id, "attachments"))
	if err != nil {
		return
	}
	callsEnc, err = s.encryptJSON(calls, messageAAD(id, "tool_calls"))
	if err != nil {
		return
	}
	resultsEnc, err = s.encryptJSON(results, messageAAD(id, "tool_results"))
	return
}

func (s *Store) DecryptMessageForHistory(r messageRecord) (llm.UnifiedMessage, error) {
	m, err := r.plain(s)
	if err != nil {
		return llm.UnifiedMessage{}, fmt.Errorf("解密消息 %s: %w", r.id, err)
	}
	return llm.UnifiedMessage{Role: m.Role, Text: m.Content, Attachments: m.Attachments, ToolCalls: m.ToolCalls, ToolResults: m.ToolResults}, nil
}
