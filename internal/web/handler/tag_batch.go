package handler

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

// assignTagID 只保留属于当前采集组的点位 ID。其他组的主键不能拿来 Save，否则会把点位搬过来。
func assignTagID(t *core.Tag, inGroup map[string]*core.Tag, byName map[string]*core.Tag) {
	if t.ID != "" {
		if _, ok := inGroup[t.ID]; ok {
			return
		}
		t.ID = ""
	}
	if match := byName[t.Name]; match != nil {
		t.ID = match.ID
		return
	}
	t.ID = uuid.NewString()
}

func tagsByID(tags []*core.Tag) map[string]*core.Tag {
	out := make(map[string]*core.Tag, len(tags))
	for _, tag := range tags {
		if tag == nil || tag.ID == "" {
			continue
		}
		out[tag.ID] = tag
	}
	return out
}

var tagCSVHeaders = []string{
	"name",
	"address",
	"dataType",
	"access",
	"unit",
	"decimal",
	"bias",
	"precision",
	"deadband",
	"reportOnChange",
	"minReportIntervalMs",
	"byteOrder",
	"unitId",
	"bit",
	"length",
}

// BatchError 描述批量点位校验或导入中的单条错误。
type BatchError struct {
	Index int    `json:"index"`
	Name  string `json:"name,omitempty"`
	Error string `json:"error"`
}

// Batch 批量新增/更新及删除同一采集组下的点位，全部通过后统一触发一次采集热重载。
func (h *TagHandler) Batch(c *gin.Context) {
	ctx := c.Request.Context()
	groupID := strings.TrimSpace(c.Param("id"))
	group, err := h.store.GetGroup(ctx, groupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if group == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	conn, err := h.store.GetConnection(ctx, group.ConnectionID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}

	var req struct {
		Upsert    []core.Tag `json:"upsert"`
		DeleteIDs []string   `json:"deleteIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}

	existingTags, err := h.store.ListTagsByGroup(ctx, groupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	deleteSet := make(map[string]struct{}, len(req.DeleteIDs))
	for _, id := range req.DeleteIDs {
		if id = strings.TrimSpace(id); id != "" {
			deleteSet[id] = struct{}{}
		}
	}
	existingByName := make(map[string]*core.Tag, len(existingTags))
	for _, et := range existingTags {
		if _, deleting := deleteSet[et.ID]; deleting {
			continue
		}
		existingByName[et.Name] = et
	}

	seenNames := make(map[string]struct{}, len(req.Upsert))
	prepared := make([]core.Tag, 0, len(req.Upsert))
	var batchErrs []BatchError

	for idx, raw := range req.Upsert {
		t := raw
		t.GroupID = groupID
		t.Name = strings.TrimSpace(t.Name)
		if t.Name == "" {
			batchErrs = append(batchErrs, BatchError{Index: idx, Error: "name is required"})
			continue
		}
		if _, dup := seenNames[t.Name]; dup {
			batchErrs = append(batchErrs, BatchError{Index: idx, Name: t.Name, Error: "duplicate tag name in batch"})
			continue
		}
		seenNames[t.Name] = struct{}{}

		assignTagID(&t, tagsByID(existingTags), existingByName)
		if match := existingByName[t.Name]; match != nil && match.ID != t.ID {
			batchErrs = append(batchErrs, BatchError{Index: idx, Name: t.Name, Error: "duplicate tag name in group"})
			continue
		}
		if t.Access == "" {
			t.Access = core.AccessRO
		}
		t.SyncLegacyToConfig()
		cfg, err := h.runner.DefaultTagConfig(group.Driver, t.Config)
		if err != nil {
			batchErrs = append(batchErrs, BatchError{Index: idx, Name: t.Name, Error: err.Error()})
			continue
		}
		t.Config = cfg
		if err := h.runner.ValidateTagConfig(group.Driver, t.Config); err != nil {
			batchErrs = append(batchErrs, BatchError{Index: idx, Name: t.Name, Error: err.Error()})
			continue
		}
		if conn != nil {
			if err := h.runner.ValidateTagForConnection(ctx, conn, t); err != nil {
				batchErrs = append(batchErrs, BatchError{Index: idx, Name: t.Name, Error: err.Error()})
				continue
			}
		}
		prepared = append(prepared, t)
	}

	if len(batchErrs) > 0 {
		c.JSON(http.StatusBadRequest, gin.H{
			"error":  batchErrs[0].Error,
			"errors": batchErrs,
		})
		return
	}

	deleteIDs := make([]string, 0, len(deleteSet))
	for delID := range deleteSet {
		deleteIDs = append(deleteIDs, delID)
	}
	if err := h.store.ApplyTagChanges(ctx, deleteIDs, prepared); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	deletedCount := len(deleteIDs)
	if err := h.runner.Reload(ctx, groupID); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"upserted": len(prepared),
		"deleted":  deletedCount,
		"items":    prepared,
	})
}

// Import 支持通过 CSV、JSON 数组或 multipart 文件批量导入点位，并支持 ?dryRun=true 预演校验。
func (h *TagHandler) Import(c *gin.Context) {
	ctx := c.Request.Context()
	groupID := strings.TrimSpace(c.Param("id"))
	group, err := h.store.GetGroup(ctx, groupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if group == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	conn, err := h.store.GetConnection(ctx, group.ConnectionID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}

	dryRunParam := strings.ToLower(strings.TrimSpace(c.Query("dryRun")))
	dryRun := dryRunParam == "true" || dryRunParam == "1"

	parsed, parseErrs, err := parseImportTagsRequest(c)
	if err != nil {
		errResp(c, http.StatusBadRequest, err)
		return
	}

	existingTags, err := h.store.ListTagsByGroup(ctx, groupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	existingByName := make(map[string]*core.Tag, len(existingTags))
	for _, et := range existingTags {
		existingByName[et.Name] = et
	}
	existingByID := tagsByID(existingTags)

	seenNames := make(map[string]struct{}, len(parsed))
	validTags := make([]core.Tag, 0, len(parsed))
	allErrors := append([]BatchError(nil), parseErrs...)

	for idx, item := range parsed {
		t := item
		t.GroupID = groupID
		t.Name = strings.TrimSpace(t.Name)
		if t.Name == "" {
			allErrors = append(allErrors, BatchError{Index: idx, Error: "name is required"})
			continue
		}
		if _, dup := seenNames[t.Name]; dup {
			allErrors = append(allErrors, BatchError{Index: idx, Name: t.Name, Error: "duplicate tag name in import"})
			continue
		}
		seenNames[t.Name] = struct{}{}

		assignTagID(&t, existingByID, existingByName)
		if t.Access == "" {
			t.Access = core.AccessRO
		}
		t.SyncLegacyToConfig()
		cfg, err := h.runner.DefaultTagConfig(group.Driver, t.Config)
		if err != nil {
			allErrors = append(allErrors, BatchError{Index: idx, Name: t.Name, Error: err.Error()})
			continue
		}
		t.Config = cfg
		if err := h.runner.ValidateTagConfig(group.Driver, t.Config); err != nil {
			allErrors = append(allErrors, BatchError{Index: idx, Name: t.Name, Error: err.Error()})
			continue
		}
		if conn != nil {
			if err := h.runner.ValidateTagForConnection(ctx, conn, t); err != nil {
				allErrors = append(allErrors, BatchError{Index: idx, Name: t.Name, Error: err.Error()})
				continue
			}
		}
		validTags = append(validTags, t)
	}

	total := len(validTags) + len(allErrors)
	if dryRun {
		c.JSON(http.StatusOK, gin.H{
			"dryRun":       true,
			"total":        total,
			"validCount":   len(validTags),
			"invalidCount": len(allErrors),
			"items":        validTags,
			"errors":       allErrors,
		})
		return
	}
	if len(allErrors) > 0 {
		c.JSON(http.StatusBadRequest, gin.H{
			"dryRun":       false,
			"total":        total,
			"validCount":   len(validTags),
			"invalidCount": len(allErrors),
			"error":        allErrors[0].Error,
			"errors":       allErrors,
		})
		return
	}

	if err := h.store.ApplyTagChanges(ctx, nil, validTags); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if err := h.runner.Reload(ctx, groupID); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"imported": len(validTags),
		"items":    validTags,
	})
}

// Export 将采集组点位导出为 CSV（默认）或 JSON 文件。
func (h *TagHandler) Export(c *gin.Context) {
	ctx := c.Request.Context()
	groupID := strings.TrimSpace(c.Param("id"))
	group, err := h.store.GetGroup(ctx, groupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	if group == nil {
		errResp(c, http.StatusNotFound, errNotFound)
		return
	}
	tags, err := h.store.ListTagsByGroup(ctx, groupID)
	if err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}

	format := strings.ToLower(strings.TrimSpace(c.DefaultQuery("format", "csv")))
	if format == "json" {
		c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "tags-"+groupID+".json"))
		c.JSON(http.StatusOK, tags)
		return
	}

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write(tagCSVHeaders)
	for _, t := range tags {
		if t == nil {
			continue
		}
		unit, _ := t.Config["unit"].(string)
		unitIDStr := ""
		if v, ok := t.Config["unitId"]; ok && v != nil {
			unitIDStr = fmt.Sprint(v)
		}
		bitStr := ""
		if v, ok := t.Config["bit"]; ok && v != nil && fmt.Sprint(v) != "0" {
			bitStr = fmt.Sprint(v)
		} else if t.Bit != 0 {
			bitStr = strconv.Itoa(t.Bit)
		}
		lenStr := ""
		if v, ok := t.Config["length"]; ok && v != nil {
			lenStr = fmt.Sprint(v)
		}
		byteOrder := t.ByteOrder
		if byteOrder == "" {
			byteOrder, _ = t.Config["byteOrder"].(string)
		}
		row := []string{
			t.Name,
			string(t.Address),
			string(t.Type),
			string(t.Access),
			unit,
			strconv.FormatFloat(t.Decimal, 'g', -1, 64),
			strconv.FormatFloat(t.Bias, 'g', -1, 64),
			strconv.Itoa(t.Precision),
			strconv.FormatFloat(t.Deadband, 'g', -1, 64),
			strconv.FormatBool(t.ReportOnChange),
			strconv.Itoa(t.MinReportIntervalMs),
			byteOrder,
			unitIDStr,
			bitStr,
			lenStr,
		}
		_ = w.Write(row)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		errResp(c, http.StatusInternalServerError, err)
		return
	}
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "tags-"+groupID+".csv"))
	c.Data(http.StatusOK, "text/csv; charset=utf-8", buf.Bytes())
}

func parseImportTagsRequest(c *gin.Context) ([]core.Tag, []BatchError, error) {
	ct := strings.ToLower(c.GetHeader("Content-Type"))
	if strings.Contains(ct, "multipart/form-data") {
		fh, err := c.FormFile("file")
		if err != nil {
			return nil, nil, fmt.Errorf("missing upload file: %w", err)
		}
		f, err := fh.Open()
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = f.Close() }()
		raw, err := io.ReadAll(io.LimitReader(f, 5<<20))
		if err != nil {
			return nil, nil, err
		}
		trimmed := bytes.TrimSpace(raw)
		if strings.HasSuffix(strings.ToLower(fh.Filename), ".json") || (len(trimmed) > 0 && (trimmed[0] == '[' || trimmed[0] == '{')) {
			return parseImportJSONBytes(trimmed)
		}
		return parseTagsCSV(trimmed)
	}

	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 5<<20))
	if err != nil {
		return nil, nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil, fmt.Errorf("empty import body")
	}

	formatHint := strings.ToLower(strings.TrimSpace(c.Query("format")))
	if formatHint == "csv" || strings.Contains(ct, "csv") {
		return parseTagsCSV(trimmed)
	}
	if trimmed[0] == '[' || trimmed[0] == '{' {
		return parseImportJSONBytes(trimmed)
	}
	return parseTagsCSV(trimmed)
}

func parseImportJSONBytes(trimmed []byte) ([]core.Tag, []BatchError, error) {
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var items []core.Tag
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, nil, fmt.Errorf("decode tags json array: %w", err)
		}
		return items, nil, nil
	}
	var env struct {
		Format  string     `json:"format"`
		Content string     `json:"content"`
		Items   []core.Tag `json:"items"`
	}
	if err := json.Unmarshal(trimmed, &env); err != nil {
		return nil, nil, fmt.Errorf("decode import json payload: %w", err)
	}
	if len(env.Items) > 0 {
		return env.Items, nil, nil
	}
	if strings.TrimSpace(env.Content) != "" {
		if strings.EqualFold(env.Format, "json") {
			return parseImportJSONBytes(bytes.TrimSpace([]byte(env.Content)))
		}
		return parseTagsCSV([]byte(env.Content))
	}
	return []core.Tag{}, nil, nil
}

func parseTagsCSV(raw []byte) ([]core.Tag, []BatchError, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	r := csv.NewReader(bytes.NewReader(raw))
	r.TrimLeadingSpace = true
	records, err := r.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("parse csv: %w", err)
	}
	if len(records) < 2 {
		return nil, nil, fmt.Errorf("csv must include header row and at least one data row")
	}

	colIdx := make(map[string]int, len(records[0]))
	for i, h := range records[0] {
		key := strings.ToLower(strings.TrimSpace(h))
		if key != "" {
			colIdx[key] = i
		}
	}
	cell := func(row []string, keys ...string) string {
		for _, k := range keys {
			if idx, ok := colIdx[k]; ok && idx < len(row) {
				return strings.TrimSpace(row[idx])
			}
		}
		return ""
	}

	tags := make([]core.Tag, 0, len(records)-1)
	var errs []BatchError
	for rowNum, row := range records[1:] {
		if len(row) == 0 {
			continue
		}
		name := cell(row, "name")
		dataType := core.DataType(cell(row, "datatype", "type"))
		access := core.Access(strings.ToLower(cell(row, "access")))
		t := core.Tag{
			Name:      name,
			Address:   core.Address(cell(row, "address")),
			Type:      dataType,
			Access:    access,
			ByteOrder: cell(row, "byteorder"),
			Config:    map[string]interface{}{},
		}

		if unit := cell(row, "unit"); unit != "" {
			t.Config["unit"] = unit
		}
		if v := cell(row, "decimal"); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				errs = append(errs, BatchError{Index: rowNum, Name: name, Error: fmt.Sprintf("invalid decimal %q", v)})
				continue
			}
			t.Decimal = f
		}
		if v := cell(row, "bias"); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				errs = append(errs, BatchError{Index: rowNum, Name: name, Error: fmt.Sprintf("invalid bias %q", v)})
				continue
			}
			t.Bias = f
		}
		if v := cell(row, "precision"); v != "" {
			p, err := strconv.Atoi(v)
			if err != nil {
				errs = append(errs, BatchError{Index: rowNum, Name: name, Error: fmt.Sprintf("invalid precision %q", v)})
				continue
			}
			t.Precision = p
		}
		if v := cell(row, "deadband"); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				errs = append(errs, BatchError{Index: rowNum, Name: name, Error: fmt.Sprintf("invalid deadband %q", v)})
				continue
			}
			t.Deadband = f
		}
		if v := cell(row, "reportonchange"); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				errs = append(errs, BatchError{Index: rowNum, Name: name, Error: fmt.Sprintf("invalid reportOnChange %q", v)})
				continue
			}
			t.ReportOnChange = b
		}
		if v := cell(row, "minreportintervalms"); v != "" {
			ms, err := strconv.Atoi(v)
			if err != nil {
				errs = append(errs, BatchError{Index: rowNum, Name: name, Error: fmt.Sprintf("invalid minReportIntervalMs %q", v)})
				continue
			}
			t.MinReportIntervalMs = ms
		}
		if v := cell(row, "unitid"); v != "" {
			uid, err := strconv.Atoi(v)
			if err != nil {
				errs = append(errs, BatchError{Index: rowNum, Name: name, Error: fmt.Sprintf("invalid unitId %q", v)})
				continue
			}
			t.Config["unitId"] = uid
		}
		if v := cell(row, "bit"); v != "" {
			bitVal, err := strconv.Atoi(v)
			if err != nil {
				errs = append(errs, BatchError{Index: rowNum, Name: name, Error: fmt.Sprintf("invalid bit %q", v)})
				continue
			}
			t.Bit = bitVal
			t.Config["bit"] = bitVal
		}
		if v := cell(row, "length"); v != "" {
			l, err := strconv.Atoi(v)
			if err != nil {
				errs = append(errs, BatchError{Index: rowNum, Name: name, Error: fmt.Sprintf("invalid length %q", v)})
				continue
			}
			t.Config["length"] = l
		}
		tags = append(tags, t)
	}
	return tags, errs, nil
}
