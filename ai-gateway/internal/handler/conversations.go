package handler

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Babanmei/magpie/ai-gateway/internal/db"
	"github.com/Babanmei/magpie/ai-gateway/internal/storage"
)

func conversationFail(c *gin.Context, err error) {
	switch {
	case errors.Is(err, db.ErrNotFound):
		fail(c, http.StatusNotFound, "not_found", "会话不存在")
	case errors.Is(err, db.ErrModelUnavailable):
		fail(c, http.StatusBadRequest, "model_unavailable", err.Error())
	case errors.Is(err, db.ErrPlaintextContent), errors.Is(err, db.ErrEncryptionRequired):
		fail(c, http.StatusInternalServerError, "encryption_error", "会话内容尚未加密或主密钥不可用")
	default:
		failErr(c, err)
	}
}

func (s *Server) conversations(c *gin.Context) {
	out, err := s.store.Conversations(c.Request.Context(), profile(c).ID)
	if err != nil {
		conversationFail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"conversations": out})
}

func (s *Server) createConversation(c *gin.Context) {
	var r struct {
		Model string `json:"model" binding:"required"`
	}
	if !bind(c, &r) {
		return
	}
	out, err := s.store.CreateConversation(c.Request.Context(), profile(c).ID, r.Model)
	if err != nil {
		conversationFail(c, err)
		return
	}
	c.JSON(http.StatusCreated, out)
}

func (s *Server) updateConversation(c *gin.Context) {
	id, ok := pathID(c)
	var r db.ConversationPatch
	if !ok || !bind(c, &r) {
		return
	}
	out, err := s.store.UpdateConversation(c.Request.Context(), profile(c).ID, id, r)
	if err != nil {
		conversationFail(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (s *Server) deleteConversation(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	paths, err := s.store.DeleteConversation(c.Request.Context(), profile(c).ID, id)
	if err != nil {
		conversationFail(c, err)
		return
	}
	// 数据库已删除；Storage 清理失败只留下密文对象，不保留明文，并记录错误但不暴露路径。
	for _, path := range paths {
		if err := s.files.Delete(c.Request.Context(), path); err != nil {
			slog.Error("删除会话附件失败", "err", err)
		}
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) conversationMessages(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	out, err := s.store.Messages(c.Request.Context(), profile(c).ID, id)
	if err != nil {
		conversationFail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"messages": out})
}

func (s *Server) conversationRunning(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	running, err := s.store.ConversationRunning(c.Request.Context(), profile(c).ID, id)
	if err != nil {
		conversationFail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"running": running})
}

var attachmentExtensions = map[string]string{
	"png": "image/png", "jpg": "image/jpeg", "jpeg": "image/jpeg", "webp": "image/webp", "pdf": "application/pdf",
}

func (s *Server) uploadAttachment(c *gin.Context) {
	conversationID, ok := pathID(c)
	if !ok {
		return
	}
	uid := profile(c).ID
	owned, err := s.store.OwnsConversation(c.Request.Context(), uid, conversationID)
	if err != nil {
		conversationFail(c, err)
		return
	}
	if !owned {
		conversationFail(c, db.ErrNotFound)
		return
	}
	name := strings.TrimSpace(c.Query("name"))
	mime := strings.ToLower(strings.TrimSpace(c.Query("mime_type")))
	if mime == "" {
		mime = strings.ToLower(strings.Split(c.ContentType(), ";")[0])
	}
	dot := strings.LastIndex(name, ".")
	if dot < 0 || dot == len(name)-1 || len(name) > 255 {
		fail(c, http.StatusBadRequest, "invalid_attachment", "文件名无效")
		return
	}
	ext := strings.ToLower(name[dot+1:])
	expected, ok := attachmentExtensions[ext]
	if !ok || (mime != "" && mime != expected) {
		fail(c, http.StatusBadRequest, "invalid_attachment", "仅支持 PNG / JPEG / WebP / PDF")
		return
	}
	mime = expected
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, storage.MaxFileBytes+1)
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			fail(c, http.StatusRequestEntityTooLarge, "attachment_too_large", "附件超过 20MB")
		} else {
			fail(c, http.StatusBadRequest, "invalid_attachment", "无法读取附件")
		}
		return
	}
	if len(raw) > storage.MaxFileBytes {
		fail(c, http.StatusRequestEntityTooLarge, "attachment_too_large", "附件超过 20MB")
		return
	}
	if http.DetectContentType(raw) != mime {
		fail(c, http.StatusBadRequest, "invalid_attachment", "附件内容与声明的类型不符")
		return
	}
	path := uid + "/" + conversationID + "/" + uuid.NewString() + "." + ext
	if err := storage.CheckPath(path, uid, conversationID); err != nil {
		fail(c, http.StatusBadRequest, "invalid_attachment", err.Error())
		return
	}
	if err := s.files.Put(c.Request.Context(), path, mime, raw); err != nil {
		failErr(c, err)
		return
	}
	kind := "image"
	if ext == "pdf" {
		kind = "pdf"
	}
	c.JSON(http.StatusCreated, gin.H{"attachment": gin.H{
		"path": path, "mime_type": mime, "name": name, "kind": kind,
	}})
}
