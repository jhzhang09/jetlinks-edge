package handler

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
	"github.com/jhzhang09/jetlinks-edge/internal/store"
)

// RuleHandler 提供本地边缘联动规则 CRUD 与试运行能力。
type RuleHandler struct {
	engine *core.RuleEngine
	runner *core.Runner
	store  *store.Store
}

// NewRuleHandler 构造规则处理器。
func NewRuleHandler(engine *core.RuleEngine, runner *core.Runner, s *store.Store) *RuleHandler {
	return &RuleHandler{engine: engine, runner: runner, store: s}
}

// List 列出所有本地规则。
func (h *RuleHandler) List(c *gin.Context) {
	items, err := h.store.ListRules(c.Request.Context())
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if items == nil {
		items = []core.EdgeRule{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

// Get 查看单条规则详情。
func (h *RuleHandler) Get(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	r, err := h.store.GetRule(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if r == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	c.JSON(http.StatusOK, r)
}

// Create 新建边缘规则。
func (h *RuleHandler) Create(c *gin.Context) {
	var r core.EdgeRule
	if err := c.ShouldBindJSON(&r); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := validateRule(&r); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	if existing, err := h.store.GetRule(c.Request.Context(), r.ID); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	} else if existing != nil {
		errResp(c, http.StatusConflict, &simpleErr{msg: "rule id already exists"})
		return
	}
	if err := h.store.SaveRule(c.Request.Context(), &r); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if h.engine != nil {
		_ = h.engine.Reload(c.Request.Context())
	}
	c.JSON(http.StatusOK, r)
}

// Update 更新边缘规则。
func (h *RuleHandler) Update(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	existing, err := h.store.GetRule(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if existing == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	var r core.EdgeRule
	if err := c.ShouldBindJSON(&r); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	r.ID = id
	r.CreatedAt = existing.CreatedAt
	if err := validateRule(&r); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}
	if err := h.store.SaveRule(c.Request.Context(), &r); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if h.engine != nil {
		_ = h.engine.Reload(c.Request.Context())
	}
	c.JSON(http.StatusOK, r)
}

// Delete 删除边缘规则。
func (h *RuleHandler) Delete(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if err := h.store.DeleteRule(c.Request.Context(), id); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if h.engine != nil {
		_ = h.engine.Reload(c.Request.Context())
	}
	c.JSON(http.StatusOK, gin.H{"id": id, "deleted": true})
}

// Test 以当前缓存点位值或请求体提供的样本值对规则条件做 dry-run 试算（不实际执行动作）。
func (h *RuleHandler) Test(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	rule, err := h.store.GetRule(c.Request.Context(), id)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if rule == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}

	var req struct {
		GroupID    string                 `json:"groupId"`
		Values     map[string]interface{} `json:"values"`
		PrevValues map[string]interface{} `json:"prevValues"`
	}
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			errResp(c, http.StatusBadRequest, err)
			return
		}
	}

	byName := make(map[string]core.TagValue)
	groupID := strings.TrimSpace(req.GroupID)
	if groupID == "" {
		groupID = rule.GroupID
	}
	if groupID != "" && h.runner != nil {
		cached := h.runner.LastValues(groupID)
		for _, tv := range cached {
			byName[tv.Name] = tv
		}
	}
	for k, v := range req.Values {
		byName[k] = core.TagValue{
			Name:    k,
			Value:   v,
			Quality: core.QualityGood,
			Time:    time.Now(),
		}
	}
	var prevByName map[string]core.TagValue
	if len(req.PrevValues) > 0 {
		prevByName = make(map[string]core.TagValue, len(req.PrevValues))
		for k, v := range req.PrevValues {
			prevByName[k] = core.TagValue{
				Name:    k,
				Value:   v,
				Quality: core.QualityGood,
				Time:    time.Now(),
			}
		}
	}

	matched, unknown, results := core.EvaluateRuleConditionsWithPrev(*rule, byName, prevByName)
	c.JSON(http.StatusOK, gin.H{
		"ruleId":     rule.ID,
		"matched":    matched,
		"unknown":    unknown,
		"conditions": results,
	})
}

// Runtime 返回所有规则的实时运行态快照与累计触发次数。
func (h *RuleHandler) Runtime(c *gin.Context) {
	items := []core.RuleRuntimeSnapshot{}
	var total uint64
	if h.engine != nil {
		items = h.engine.RuntimeSnapshots()
		total = h.engine.TriggeredTotal()
	}
	c.JSON(http.StatusOK, gin.H{
		"items":          items,
		"triggeredTotal": total,
	})
}

func validateRule(r *core.EdgeRule) error {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" {
		return errMissingField("name")
	}
	if r.Logic == "" {
		r.Logic = "and"
	}
	r.Logic = strings.ToLower(strings.TrimSpace(r.Logic))
	if r.Logic != "and" && r.Logic != "or" {
		return fmt.Errorf("rule logic must be 'and' or 'or'")
	}
	for i, cond := range r.Conditions {
		if strings.TrimSpace(cond.TagName) == "" {
			return fmt.Errorf("conditions[%d].tagName is required", i)
		}
		switch strings.ToLower(strings.TrimSpace(cond.Operator)) {
		case "gt", "gte", "lt", "lte", "eq", "neq", "between", "outside", "contains", "changed", "delta_gt", "bad_quality":
		default:
			return fmt.Errorf("unsupported condition operator %q", cond.Operator)
		}
	}
	for i, act := range r.Actions {
		switch strings.ToLower(strings.TrimSpace(act.Type)) {
		case "raise_alarm", "write_tag", "emit_event", "log":
		default:
			return fmt.Errorf("unsupported action type %q at index %d", act.Type, i)
		}
	}
	return nil
}
