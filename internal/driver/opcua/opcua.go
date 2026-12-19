// Package opcua 实现 OPC UA 南向插件。
//
// 本驱动包含：
//  1. 匿名或用户名密码安全登录。
//  2. 基于 NodeID 的批量点位（Tag）并行读取与单点位写入。
//  3. 高可用的连接生命周期管理。
//
// @author jhzhang
// @date 2026-06-07
package opcua

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gopcua/opcua"
	"github.com/gopcua/opcua/ua"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

// DriverName 统一注册名称。
const DriverName = "opc-ua"

// driverImpl OPC UA 驱动实现。
type driverImpl struct {
	name   string
	cfg    OPCUAConfig
	mu     sync.Mutex
	client *opcua.Client
	stats  map[string]int64

	pushFn     func(groupID string, values []core.TagValue)
	subMu      sync.Mutex
	subCancels map[string]context.CancelFunc
	subGroups  map[string]opcuaSubGroup
	subWG      sync.WaitGroup

	reconnectDelay time.Duration
	nextConnect    time.Time
	lastError      string
	lastTime       time.Time

	// connectMu 串行化拨号。读路径和订阅重连协程不能同时新建会话。
	connectMu sync.Mutex
	stopCh    chan struct{}
	stopOnce  sync.Once
	stopped   bool
}

type opcuaSubGroup struct {
	group core.Group
	tags  []core.Tag
}

var (
	_ core.TagValidator   = (*driverImpl)(nil)
	_ core.BatchTagWriter = (*driverImpl)(nil)
	_ core.DataPusher     = (*driverImpl)(nil)
	_ core.GroupSyncer    = (*driverImpl)(nil)
)

// OPCUAConfig 驱动连接参数配置结构。
type OPCUAConfig struct {
	Endpoint string        `json:"endpoint"`
	Policy   string        `json:"policy"`   // None, Basic256Sha256, Basic128Rsa15
	Mode     string        `json:"mode"`     // None, Sign, SignAndEncrypt
	Auth     string        `json:"auth"`     // Anonymous, Username
	Username string        `json:"username"` // Username auth user
	Password string        `json:"password"` // Username auth password
	CertFile string        `json:"certFile"` // Client X.509 cert PEM/DER path
	KeyFile  string        `json:"keyFile"`  // Client private key PEM path
	Timeout  time.Duration `json:"timeout"`
}

// NewDriver 工厂创建函数。
func NewDriver(ctx context.Context, name string, cfg core.DriverConfig) (core.SouthDriver, error) {
	oc, err := parseConfig(cfg.Config)
	if err != nil {
		return nil, err
	}
	if _, configured := cfg.Config["timeout"]; !configured && cfg.ReadTimeout > 0 {
		oc.Timeout = cfg.ReadTimeout
	}
	reconnectDelay := cfg.ReconnectDelay
	if reconnectDelay <= 0 {
		reconnectDelay = 5 * time.Second
	}
	drv := &driverImpl{
		name:           name,
		cfg:            oc,
		stats:          map[string]int64{},
		subCancels:     map[string]context.CancelFunc{},
		subGroups:      map[string]opcuaSubGroup{},
		reconnectDelay: reconnectDelay,
		stopCh:         make(chan struct{}),
	}
	go drv.reconnectLoop()
	return drv, nil
}

// Register 挂载到边缘核心驱动管理器。
func Register(r *core.DriverRegistry) {
	r.RegisterExtension(Descriptor(), NewDriver)
}

// Descriptor 驱动 Schema 描述元信息。
func Descriptor() core.ExtensionDescriptor {
	return core.ExtensionDescriptor{
		Type:         DriverName,
		Name:         "OPC UA",
		Description:  "通过 OPC UA 协议从工业 PLC 周期采集或订阅写入点位",
		Version:      "1.0.0",
		Capabilities: []string{"polling", "subscribe", "read", "write", "batch-write", "validate-tag", "browse"},
		ConnectionSchema: []core.ConfigField{
			{Key: "endpoint", Label: "端点地址", Type: core.ConfigFieldText, Required: true, Placeholder: "opc.tcp://127.0.0.1:4840"},
			{Key: "policy", Label: "安全策略", Type: core.ConfigFieldSelect, Required: true, DefaultValue: "None", Options: []core.ConfigOption{
				{Label: "None", Value: "None"},
				{Label: "Basic256Sha256", Value: "Basic256Sha256"},
				{Label: "Basic128Rsa15", Value: "Basic128Rsa15"},
			}},
			{Key: "mode", Label: "安全模式", Type: core.ConfigFieldSelect, Required: true, DefaultValue: "None", Options: []core.ConfigOption{
				{Label: "None", Value: "None"},
				{Label: "Sign", Value: "Sign"},
				{Label: "SignAndEncrypt", Value: "SignAndEncrypt"},
			}},
			{Key: "auth", Label: "认证方式", Type: core.ConfigFieldSelect, Required: true, DefaultValue: "Anonymous", Options: []core.ConfigOption{
				{Label: "Anonymous", Value: "Anonymous"},
				{Label: "Username", Value: "Username"},
			}},
			{Key: "username", Label: "用户名", Type: core.ConfigFieldText, Required: false},
			{Key: "password", Label: "密码", Type: core.ConfigFieldPassword, Required: false},
			{Key: "certFile", Label: "客户端证书路径", Type: core.ConfigFieldText, Required: false, Placeholder: "/etc/jetlinks-edge/opcua-cert.pem"},
			{Key: "keyFile", Label: "客户端私钥路径", Type: core.ConfigFieldText, Required: false, Placeholder: "/etc/jetlinks-edge/opcua-key.pem"},
			{Key: "timeout", Label: "请求超时", Type: core.ConfigFieldText, DefaultValue: "10s", Placeholder: "10s"},
		},
		TagSchema: []core.ConfigField{
			{Key: "nodeId", Label: "节点 ID", Type: core.ConfigFieldText, Required: true, Placeholder: "ns=2;s=Device.Channel.Tag1"},
		},
	}
}

func parseConfig(cfg map[string]interface{}) (OPCUAConfig, error) {
	endpoint, _ := cfg["endpoint"].(string)
	if endpoint == "" {
		return OPCUAConfig{}, errors.New("endpoint required")
	}
	policy, _ := cfg["policy"].(string)
	if policy == "" {
		policy = "None"
	}
	mode, _ := cfg["mode"].(string)
	if mode == "" {
		mode = "None"
	}
	auth, _ := cfg["auth"].(string)
	if auth == "" {
		auth = "Anonymous"
	}
	username, _ := cfg["username"].(string)
	password, _ := cfg["password"].(string)
	certFile, _ := cfg["certFile"].(string)
	keyFile, _ := cfg["keyFile"].(string)

	timeout := 10 * time.Second
	if tStr, ok := cfg["timeout"].(string); ok && tStr != "" {
		if d, err := time.ParseDuration(tStr); err == nil {
			timeout = d
		}
	}
	if timeout < 5*time.Second {
		timeout = 5 * time.Second
	}

	return OPCUAConfig{
		Endpoint: strings.TrimSpace(endpoint),
		Policy:   policy,
		Mode:     mode,
		Auth:     auth,
		Username: username,
		Password: password,
		CertFile: strings.TrimSpace(certFile),
		KeyFile:  strings.TrimSpace(keyFile),
		Timeout:  timeout,
	}, nil
}

func getSecurityPolicy(policy string) string {
	switch policy {
	case "Basic256Sha256":
		return "http://opcfoundation.org/UA/SecurityPolicy#Basic256Sha256"
	case "Basic128Rsa15":
		return "http://opcfoundation.org/UA/SecurityPolicy#Basic128Rsa15"
	default:
		return "http://opcfoundation.org/UA/SecurityPolicy#None"
	}
}

func getMessageSecurityMode(mode string) ua.MessageSecurityMode {
	switch mode {
	case "Sign":
		return ua.MessageSecurityModeSign
	case "SignAndEncrypt":
		return ua.MessageSecurityModeSignAndEncrypt
	default:
		return ua.MessageSecurityModeNone
	}
}

func (d *driverImpl) securityEnabled() bool {
	return (d.cfg.Policy != "" && !strings.EqualFold(d.cfg.Policy, "None")) ||
		(d.cfg.Mode != "" && !strings.EqualFold(d.cfg.Mode, "None"))
}

func (d *driverImpl) buildClientOptions(ctx context.Context) ([]opcua.Option, error) {
	var opts []opcua.Option
	if d.cfg.Timeout > 0 {
		opts = append(opts, opcua.RequestTimeout(d.cfg.Timeout))
	}

	authType := ua.UserTokenTypeAnonymous
	if strings.EqualFold(d.cfg.Auth, "Username") {
		authType = ua.UserTokenTypeFromString("UserName")
	}

	if d.securityEnabled() {
		// gopcua v0.9.1 在校验 OpenSecureChannel 之前，会用请求里的 SenderCertificate
		// 覆盖本地保存的 RemoteCertificate。GetEndpoints 本身也不认证对端。
		// 因此应用层钉住发现阶段的证书，挡不住路径上的证书替换；要修需要改库。
		if d.cfg.CertFile == "" || d.cfg.KeyFile == "" {
			return nil, errors.New("opcua: certFile and keyFile are required when security policy or mode is enabled")
		}
		endpoints, err := opcua.GetEndpoints(ctx, d.cfg.Endpoint)
		if err != nil {
			return nil, fmt.Errorf("opcua get endpoints: %w", err)
		}
		ep, err := opcua.SelectEndpoint(endpoints, getSecurityPolicy(d.cfg.Policy), getMessageSecurityMode(d.cfg.Mode))
		if err != nil || ep == nil {
			if err == nil {
				err = errors.New("no matching endpoint found")
			}
			return nil, fmt.Errorf("opcua select endpoint (%s/%s): %w", d.cfg.Policy, d.cfg.Mode, err)
		}
		opts = append(opts,
			opcua.SecurityFromEndpoint(ep, authType),
			opcua.CertificateFile(d.cfg.CertFile),
			opcua.PrivateKeyFile(d.cfg.KeyFile),
		)
	} else {
		opts = append(opts,
			opcua.SecurityPolicy(getSecurityPolicy(d.cfg.Policy)),
			opcua.SecurityMode(getMessageSecurityMode(d.cfg.Mode)),
		)
	}

	if strings.EqualFold(d.cfg.Auth, "Username") {
		opts = append(opts, opcua.AuthUsername(d.cfg.Username, d.cfg.Password))
	} else {
		opts = append(opts, opcua.AuthAnonymous())
	}
	return opts, nil
}

// Name 驱动名称。
func (d *driverImpl) Name() string {
	return d.name
}

// Connect 建立连接并开启会话。已有会话时直接返回，避免重连协程拆掉刚刚建好的连接。
func (d *driverImpl) Connect(ctx context.Context) error {
	d.connectMu.Lock()
	defer d.connectMu.Unlock()

	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return errors.New("opcua driver stopped")
	}
	if d.client != nil {
		d.mu.Unlock()
		return nil
	}
	if !d.nextConnect.IsZero() && time.Now().Before(d.nextConnect) {
		next := d.nextConnect
		d.mu.Unlock()
		return fmt.Errorf("opcua reconnect delayed until %s", next.Format(time.RFC3339))
	}
	d.mu.Unlock()

	timeout := d.cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	connectCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	opts, err := d.buildClientOptions(connectCtx)
	if err != nil {
		d.mu.Lock()
		d.lastError = err.Error()
		d.lastTime = time.Now()
		d.mu.Unlock()
		return err
	}

	c, err := opcua.NewClient(d.cfg.Endpoint, opts...)
	if err != nil {
		d.mu.Lock()
		if ctx == nil || ctx.Err() == nil {
			d.nextConnect = time.Now().Add(d.reconnectDelay)
		}
		d.lastError = err.Error()
		d.lastTime = time.Now()
		d.mu.Unlock()
		return fmt.Errorf("new opcua client failed: %w", err)
	}

	if err := c.Connect(connectCtx); err != nil {
		d.mu.Lock()
		if ctx == nil || ctx.Err() == nil {
			d.nextConnect = time.Now().Add(d.reconnectDelay)
		}
		d.lastError = err.Error()
		d.lastTime = time.Now()
		d.mu.Unlock()
		return fmt.Errorf("opcua client connect failed: %w", err)
	}

	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		_ = c.Close(context.Background())
		return errors.New("opcua driver stopped")
	}
	d.client = c
	d.nextConnect = time.Time{}
	d.lastError = ""
	d.lastTime = time.Now()
	d.mu.Unlock()
	d.startSubscriptions(c)
	return nil
}

// reconnectLoop 只在存在订阅组且当前没有会话时拨号。
// 纯轮询组靠下一次 ReadTags 触发 Connect，这里不能帮它们提前拨号。
func (d *driverImpl) reconnectLoop() {
	interval := d.reconnectDelay
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-d.stopCh:
			return
		case <-ticker.C:
			d.subMu.Lock()
			hasSubs := len(d.subGroups) > 0
			d.subMu.Unlock()
			if !hasSubs {
				continue
			}
			d.mu.Lock()
			need := !d.stopped && d.client == nil && (d.nextConnect.IsZero() || !time.Now().Before(d.nextConnect))
			d.mu.Unlock()
			if !need {
				continue
			}
			timeout := d.cfg.Timeout
			if timeout <= 0 {
				timeout = 10 * time.Second
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			_ = d.Connect(ctx)
			cancel()
		}
	}
}

func resolveTagNodeID(t core.Tag) (*ua.NodeID, string, error) {
	nodeStr, _ := t.Config["nodeId"].(string)
	nodeStr = strings.TrimSpace(nodeStr)
	if nodeStr == "" {
		nodeStr = strings.TrimSpace(string(t.Address))
	}
	if nodeStr == "" {
		return nil, "", errors.New("opcua: nodeId or address is required")
	}
	id, err := ua.ParseNodeID(nodeStr)
	if err != nil {
		return nil, nodeStr, fmt.Errorf("opcua: invalid nodeId %q: %w", nodeStr, err)
	}
	return id, nodeStr, nil
}

// ReadTags 并发批量读取。
func (d *driverImpl) ReadTags(ctx context.Context, tags []core.Tag) ([]core.TagValue, error) {
	out := make([]core.TagValue, len(tags))
	var readNodes []*ua.ReadValueID
	var indices []int

	for i, t := range tags {
		if t.Access == core.AccessWO {
			out[i] = core.TagValue{
				TagID:   t.ID,
				Name:    t.Name,
				Quality: core.QualityBad,
				Error:   "tag is write-only",
				Time:    time.Now(),
			}
			continue
		}
		nodeID, _, err := resolveTagNodeID(t)
		if err != nil {
			out[i] = core.TagValue{
				TagID:   t.ID,
				Name:    t.Name,
				Quality: core.QualityBad,
				Error:   "invalid nodeId configuration",
				Time:    time.Now(),
			}
			continue
		}
		readNodes = append(readNodes, &ua.ReadValueID{
			NodeID:      nodeID,
			AttributeID: ua.AttributeIDValue,
		})
		indices = append(indices, i)
	}

	if len(readNodes) == 0 {
		return out, nil
	}

	d.mu.Lock()
	client := d.client
	d.mu.Unlock()

	if client == nil {
		if err := d.Connect(ctx); err != nil {
			for _, idx := range indices {
				t := tags[idx]
				out[idx] = core.TagValue{
					TagID:   t.ID,
					Name:    t.Name,
					Quality: core.QualityBad,
					Error:   err.Error(),
					Time:    time.Now(),
				}
			}
			return out, nil
		}
		d.mu.Lock()
		client = d.client
		d.mu.Unlock()
	}

	req := &ua.ReadRequest{
		NodesToRead: readNodes,
	}

	resp, err := client.Read(ctx, req)
	if err != nil {
		d.mu.Lock()
		if !isCallerContextError(ctx, err) {
			if d.client == client {
				_ = client.Close(context.Background())
				d.client = nil
			}
			d.nextConnect = time.Now().Add(d.reconnectDelay)
		}
		d.lastError = err.Error()
		d.lastTime = time.Now()
		d.stats["err"]++
		d.mu.Unlock()
		return nil, err
	}

	if resp.Results == nil || len(resp.Results) != len(readNodes) {
		return nil, errors.New("invalid read response from server")
	}

	var okCount int64
	for idx, res := range resp.Results {
		originalIdx := indices[idx]
		tag := tags[originalIdx]
		tv := dataValueToTagValue(tag, res)
		out[originalIdx] = tv
		if tv.Quality == core.QualityGood {
			okCount++
		}
	}

	d.mu.Lock()
	d.lastError = ""
	d.lastTime = time.Now()
	d.stats["ok.read"] += okCount
	d.mu.Unlock()

	return out, nil
}

func dataValueToTagValue(tag core.Tag, res *ua.DataValue) core.TagValue {
	now := time.Now()
	if res == nil {
		return core.TagValue{
			TagID:   tag.ID,
			Name:    tag.Name,
			Quality: core.QualityBad,
			Error:   "nil data value",
			Time:    now,
		}
	}
	if res.Status != ua.StatusOK {
		return core.TagValue{
			TagID:   tag.ID,
			Name:    tag.Name,
			Quality: core.QualityBad,
			Error:   fmt.Sprintf("status: %v", res.Status),
			Time:    now,
		}
	}
	if res.Value == nil {
		return core.TagValue{
			TagID:   tag.ID,
			Name:    tag.Name,
			Quality: core.QualityBad,
			Error:   "nil variant value",
			Time:    now,
		}
	}
	return core.TagValue{
		TagID:   tag.ID,
		Name:    tag.Name,
		Value:   res.Value.Value(),
		Quality: core.QualityGood,
		Time:    now,
	}
}

// isCallerContextError 只把调用方取消当成“会话不必回收”。
// 采集读超时是 DeadlineExceeded：驱动自己的请求超时下限是 5s，采集超时更短时必须关掉挂起的会话。
func isCallerContextError(ctx context.Context, err error) bool {
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		return true
	}
	return errors.Is(err, context.Canceled)
}

// WriteTag 写入单点位。
// ValidateTag 实现 core.TagValidator，校验 OPC UA NodeID 与数据类型是否合法。
func (d *driverImpl) ValidateTag(tag core.Tag) error {
	if _, _, err := resolveTagNodeID(tag); err != nil {
		return err
	}
	if tag.Type != "" {
		if !isSupportedOPCUAType(tag.Type) {
			return fmt.Errorf("opcua: unsupported dataType %q", tag.Type)
		}
	}
	return nil
}

func isSupportedOPCUAType(t core.DataType) bool {
	switch t {
	case core.TypeBool,
		core.TypeInt16, core.TypeUInt16,
		core.TypeInt32, core.TypeUInt32,
		core.TypeInt64, core.TypeUInt64,
		core.TypeFloat32, core.TypeFloat64,
		core.TypeString, core.TypeBytes:
		return true
	default:
		return false
	}
}

func (d *driverImpl) WriteTag(ctx context.Context, tag core.Tag, value interface{}) error {
	if tag.Access == core.AccessRO {
		return core.ErrTagReadOnly
	}
	d.mu.Lock()
	client := d.client
	d.mu.Unlock()

	if client == nil {
		if err := d.Connect(ctx); err != nil {
			return err
		}
		d.mu.Lock()
		client = d.client
		d.mu.Unlock()
	}

	nodeID, _, err := resolveTagNodeID(tag)
	if err != nil {
		return err
	}

	coerced, err := coerceVariantValue(tag.Type, value)
	if err != nil {
		return fmt.Errorf("invalid value for write: %w", err)
	}
	variant, err := ua.NewVariant(coerced)
	if err != nil {
		return fmt.Errorf("invalid value for write: %w", err)
	}

	req := &ua.WriteRequest{
		NodesToWrite: []*ua.WriteValue{
			{
				NodeID:      nodeID,
				AttributeID: ua.AttributeIDValue,
				Value: &ua.DataValue{
					Value: variant,
				},
			},
		},
	}

	resp, err := client.Write(ctx, req)
	if err != nil {
		d.mu.Lock()
		if !isCallerContextError(ctx, err) {
			if d.client == client {
				_ = client.Close(context.Background())
				d.client = nil
			}
			d.nextConnect = time.Now().Add(d.reconnectDelay)
		}
		d.lastError = err.Error()
		d.lastTime = time.Now()
		d.stats["err"]++
		d.mu.Unlock()
		return err
	}

	if len(resp.Results) == 0 {
		return errors.New("no result from server")
	}

	if resp.Results[0] != ua.StatusOK {
		return fmt.Errorf("write failed with status: %v", resp.Results[0])
	}

	d.mu.Lock()
	d.stats["ok.write"]++
	d.lastError = ""
	d.lastTime = time.Now()
	d.mu.Unlock()
	return nil
}

// WriteTags 实现 core.BatchTagWriter，合并同一批 OPC UA 节点为单次 WriteRequest。
func (d *driverImpl) WriteTags(ctx context.Context, writes []core.TagWrite) []core.TagWriteResult {
	results := make([]core.TagWriteResult, len(writes))
	if len(writes) == 0 {
		return results
	}

	var nodesToWrite []*ua.WriteValue
	var indices []int

	for i, w := range writes {
		results[i] = core.TagWriteResult{TagID: w.Tag.ID}
		if w.Tag.Access == core.AccessRO {
			results[i].Error = core.ErrTagReadOnly
			continue
		}
		nodeID, _, err := resolveTagNodeID(w.Tag)
		if err != nil {
			results[i].Error = err
			continue
		}
		coerced, err := coerceVariantValue(w.Tag.Type, w.Value)
		if err != nil {
			results[i].Error = fmt.Errorf("invalid value for write: %w", err)
			continue
		}
		variant, err := ua.NewVariant(coerced)
		if err != nil {
			results[i].Error = fmt.Errorf("invalid value for write: %w", err)
			continue
		}
		nodesToWrite = append(nodesToWrite, &ua.WriteValue{
			NodeID:      nodeID,
			AttributeID: ua.AttributeIDValue,
			Value:       &ua.DataValue{Value: variant},
		})
		indices = append(indices, i)
	}

	if len(nodesToWrite) == 0 {
		return results
	}

	client, err := d.getOrConnect(ctx)
	if err != nil {
		for _, idx := range indices {
			results[idx].Error = err
		}
		return results
	}

	resp, err := client.Write(ctx, &ua.WriteRequest{NodesToWrite: nodesToWrite})
	if err != nil {
		d.mu.Lock()
		if !isCallerContextError(ctx, err) {
			if d.client == client {
				_ = client.Close(context.Background())
				d.client = nil
			}
			d.nextConnect = time.Now().Add(d.reconnectDelay)
		}
		d.lastError = err.Error()
		d.lastTime = time.Now()
		d.stats["err"]++
		d.mu.Unlock()
		for _, idx := range indices {
			results[idx].Error = err
		}
		return results
	}

	var okWrites int64
	for j, idx := range indices {
		if j >= len(resp.Results) {
			results[idx].Error = errors.New("missing write status in server response")
			continue
		}
		if resp.Results[j] != ua.StatusOK {
			results[idx].Error = fmt.Errorf("write failed with status: %v", resp.Results[j])
			continue
		}
		okWrites++
	}
	if okWrites > 0 {
		d.mu.Lock()
		d.stats["ok.write"] += okWrites
		d.lastError = ""
		d.lastTime = time.Now()
		d.mu.Unlock()
	}
	return results
}

func coerceVariantValue(typ core.DataType, value interface{}) (interface{}, error) {
	switch typ {
	case core.TypeBool:
		switch x := value.(type) {
		case bool:
			return x, nil
		case string:
			s := strings.ToLower(strings.TrimSpace(x))
			switch s {
			case "true", "1", "on", "yes":
				return true, nil
			case "false", "0", "off", "no":
				return false, nil
			}
			return strconv.ParseBool(s)
		default:
			f, err := asFloat64(value)
			if err != nil {
				return nil, err
			}
			return f != 0, nil
		}
	case core.TypeInt16:
		i, err := asInt64(value)
		if err != nil {
			return nil, err
		}
		if i < math.MinInt16 || i > math.MaxInt16 {
			return nil, fmt.Errorf("value %d out of int16 range", i)
		}
		return int16(i), nil
	case core.TypeUInt16:
		u, err := asUint64(value)
		if err != nil {
			return nil, err
		}
		if u > math.MaxUint16 {
			return nil, fmt.Errorf("value %d out of uint16 range", u)
		}
		return uint16(u), nil
	case core.TypeInt32:
		i, err := asInt64(value)
		if err != nil {
			return nil, err
		}
		if i < math.MinInt32 || i > math.MaxInt32 {
			return nil, fmt.Errorf("value %d out of int32 range", i)
		}
		return int32(i), nil
	case core.TypeUInt32:
		u, err := asUint64(value)
		if err != nil {
			return nil, err
		}
		if u > math.MaxUint32 {
			return nil, fmt.Errorf("value %d out of uint32 range", u)
		}
		return uint32(u), nil
	case core.TypeInt64:
		return asInt64(value)
	case core.TypeUInt64:
		return asUint64(value)
	case core.TypeFloat32:
		f, err := asFloat64(value)
		if err != nil {
			return nil, err
		}
		return float32(f), nil
	case core.TypeFloat64:
		return asFloat64(value)
	case core.TypeString:
		if s, ok := value.(string); ok {
			return s, nil
		}
		return fmt.Sprintf("%v", value), nil
	case core.TypeBytes:
		switch x := value.(type) {
		case []byte:
			out := make([]byte, len(x))
			copy(out, x)
			return out, nil
		case string:
			clean := strings.ReplaceAll(strings.TrimSpace(x), " ", "")
			clean = strings.TrimPrefix(clean, "0x")
			clean = strings.TrimPrefix(clean, "0X")
			if b, err := hex.DecodeString(clean); err == nil {
				return b, nil
			}
			return []byte(x), nil
		default:
			return nil, fmt.Errorf("cannot convert %T to bytes", value)
		}
	case "":
		return value, nil
	default:
		return value, nil
	}
}

func asInt64(v interface{}) (int64, error) {
	switch x := v.(type) {
	case int:
		return int64(x), nil
	case int8:
		return int64(x), nil
	case int16:
		return int64(x), nil
	case int32:
		return int64(x), nil
	case int64:
		return x, nil
	case uint:
		return int64(x), nil
	case uint8:
		return int64(x), nil
	case uint16:
		return int64(x), nil
	case uint32:
		return int64(x), nil
	case uint64:
		if x > math.MaxInt64 {
			return 0, fmt.Errorf("uint64 %d overflows int64", x)
		}
		return int64(x), nil
	case float32:
		return int64(x), nil
	case float64:
		return int64(x), nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case string:
		s := strings.TrimSpace(x)
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return i, nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, err
		}
		return int64(f), nil
	default:
		return 0, fmt.Errorf("cannot convert %T to int64", v)
	}
}

func asUint64(v interface{}) (uint64, error) {
	switch x := v.(type) {
	case uint:
		return uint64(x), nil
	case uint8:
		return uint64(x), nil
	case uint16:
		return uint64(x), nil
	case uint32:
		return uint64(x), nil
	case uint64:
		return x, nil
	case int:
		if x < 0 {
			return 0, fmt.Errorf("negative value %d for unsigned type", x)
		}
		return uint64(x), nil
	case int8:
		if x < 0 {
			return 0, fmt.Errorf("negative value %d for unsigned type", x)
		}
		return uint64(x), nil
	case int16:
		if x < 0 {
			return 0, fmt.Errorf("negative value %d for unsigned type", x)
		}
		return uint64(x), nil
	case int32:
		if x < 0 {
			return 0, fmt.Errorf("negative value %d for unsigned type", x)
		}
		return uint64(x), nil
	case int64:
		if x < 0 {
			return 0, fmt.Errorf("negative value %d for unsigned type", x)
		}
		return uint64(x), nil
	case float32:
		if x < 0 {
			return 0, fmt.Errorf("negative value %v for unsigned type", x)
		}
		return uint64(x), nil
	case float64:
		if x < 0 {
			return 0, fmt.Errorf("negative value %v for unsigned type", x)
		}
		return uint64(x), nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case string:
		s := strings.TrimSpace(x)
		if u, err := strconv.ParseUint(s, 10, 64); err == nil {
			return u, nil
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || f < 0 {
			return 0, fmt.Errorf("invalid unsigned value %q", x)
		}
		return uint64(f), nil
	default:
		return 0, fmt.Errorf("cannot convert %T to uint64", v)
	}
}

func asFloat64(v interface{}) (float64, error) {
	switch x := v.(type) {
	case float32:
		return float64(x), nil
	case float64:
		return x, nil
	case int:
		return float64(x), nil
	case int8:
		return float64(x), nil
	case int16:
		return float64(x), nil
	case int32:
		return float64(x), nil
	case int64:
		return float64(x), nil
	case uint:
		return float64(x), nil
	case uint8:
		return float64(x), nil
	case uint16:
		return float64(x), nil
	case uint32:
		return float64(x), nil
	case uint64:
		return float64(x), nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case string:
		return strconv.ParseFloat(strings.TrimSpace(x), 64)
	default:
		return 0, fmt.Errorf("cannot convert %T to float64", v)
	}
}

// SetPushHandler 实现 core.DataPusher，注册异步数据推送回调。
func (d *driverImpl) SetPushHandler(fn func(groupID string, values []core.TagValue)) {
	d.subMu.Lock()
	d.pushFn = fn
	d.subMu.Unlock()
}

func (d *driverImpl) emitPush(groupID string, values []core.TagValue) {
	if len(values) == 0 {
		return
	}
	d.subMu.Lock()
	fn := d.pushFn
	d.subMu.Unlock()
	if fn != nil {
		fn(groupID, values)
	}
}

// SyncGroup 实现 core.GroupSyncer：当采集组模式为 subscribe 时建立 OPC UA 数据变化订阅。
func (d *driverImpl) SyncGroup(_ context.Context, group *core.Group, tags []*core.Tag) error {
	if group == nil || group.ID == "" {
		return nil
	}
	if !strings.EqualFold(group.Mode, core.GroupModeSubscribe) {
		return d.RemoveGroup(context.Background(), group.ID)
	}

	tagCopies := make([]core.Tag, 0, len(tags))
	for _, t := range tags {
		if t == nil || t.Access == core.AccessWO {
			continue
		}
		if _, _, err := resolveTagNodeID(*t); err != nil {
			continue
		}
		cp := *t
		cp.SyncLegacyToConfig()
		tagCopies = append(tagCopies, cp)
	}
	entry := opcuaSubGroup{
		group: *group,
		tags:  tagCopies,
	}

	d.stopGroupSubscription(group.ID)
	d.subMu.Lock()
	if d.subGroups == nil {
		d.subGroups = map[string]opcuaSubGroup{}
	}
	d.subGroups[group.ID] = entry
	d.subMu.Unlock()

	d.mu.Lock()
	c := d.client
	d.mu.Unlock()
	if c != nil {
		return d.startGroupSubscription(c, group.ID, entry)
	}
	return nil
}

// RemoveGroup 实现 core.GroupSyncer，取消对应采集组的 OPC UA 订阅。
func (d *driverImpl) RemoveGroup(_ context.Context, groupID string) error {
	d.subMu.Lock()
	delete(d.subGroups, groupID)
	d.subMu.Unlock()
	d.stopGroupSubscription(groupID)
	return nil
}

func (d *driverImpl) startSubscriptions(c *opcua.Client) {
	if c == nil {
		return
	}
	d.subMu.Lock()
	entries := make(map[string]opcuaSubGroup, len(d.subGroups))
	for k, v := range d.subGroups {
		entries[k] = v
	}
	d.subMu.Unlock()
	for id, entry := range entries {
		d.stopGroupSubscription(id)
		_ = d.startGroupSubscription(c, id, entry)
	}
}

func (d *driverImpl) stopGroupSubscription(groupID string) {
	d.subMu.Lock()
	cancel, ok := d.subCancels[groupID]
	if ok {
		delete(d.subCancels, groupID)
	}
	d.subMu.Unlock()
	if ok && cancel != nil {
		cancel()
	}
}

func (d *driverImpl) stopAllSubscriptions() {
	d.subMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(d.subCancels))
	for id, cancel := range d.subCancels {
		cancels = append(cancels, cancel)
		delete(d.subCancels, id)
	}
	d.subMu.Unlock()
	for _, cancel := range cancels {
		if cancel != nil {
			cancel()
		}
	}
	d.subWG.Wait()
}

func (d *driverImpl) startGroupSubscription(c *opcua.Client, groupID string, entry opcuaSubGroup) error {
	if c == nil || len(entry.tags) == 0 {
		return nil
	}
	interval := time.Duration(entry.group.IntervalMs) * time.Millisecond
	if interval <= 0 {
		interval = time.Second
	}
	subCtx, cancel := context.WithCancel(context.Background())

	d.subMu.Lock()
	if d.subCancels == nil {
		d.subCancels = map[string]context.CancelFunc{}
	}
	d.subCancels[groupID] = cancel
	d.subMu.Unlock()

	notifyCh := make(chan *opcua.PublishNotificationData, 32)
	sub, err := c.Subscribe(subCtx, &opcua.SubscriptionParameters{
		Interval: interval,
	}, notifyCh)
	if err != nil {
		cancel()
		d.stopGroupSubscription(groupID)
		return fmt.Errorf("opcua subscribe group %s: %w", groupID, err)
	}

	items := make([]*ua.MonitoredItemCreateRequest, 0, len(entry.tags))
	handleToTag := make(map[uint32]core.Tag, len(entry.tags))
	for idx, t := range entry.tags {
		nodeID, _, err := resolveTagNodeID(t)
		if err != nil {
			continue
		}
		handle := uint32(idx + 1)
		handleToTag[handle] = t
		items = append(items, opcua.NewMonitoredItemCreateRequestWithDefaults(nodeID, ua.AttributeIDValue, handle))
	}
	if len(items) == 0 {
		cancel()
		_ = sub.Cancel(context.Background())
		return nil
	}
	if _, err := sub.Monitor(subCtx, ua.TimestampsToReturnBoth, items...); err != nil {
		cancel()
		_ = sub.Cancel(context.Background())
		d.stopGroupSubscription(groupID)
		return fmt.Errorf("opcua monitor group %s: %w", groupID, err)
	}

	d.subWG.Add(1)
	go func() {
		defer d.subWG.Done()
		defer func() {
			cancelCtx, cfn := context.WithTimeout(context.Background(), 2*time.Second)
			_ = sub.Cancel(cancelCtx)
			cfn()
		}()
		for {
			select {
			case <-subCtx.Done():
				return
			case res, ok := <-notifyCh:
				if subCtx.Err() != nil {
					return
				}
				if !ok || res == nil || res.Error != nil {
					d.dropClient(c)
					return
				}
				dcn, ok := res.Value.(*ua.DataChangeNotification)
				if !ok || dcn == nil {
					continue
				}
				if vals := notificationsToTagValues(dcn, handleToTag); len(vals) > 0 {
					d.emitPush(groupID, vals)
				}
			}
		}
	}()
	return nil
}

func notificationsToTagValues(dcn *ua.DataChangeNotification, handleToTag map[uint32]core.Tag) []core.TagValue {
	if dcn == nil || len(dcn.MonitoredItems) == 0 {
		return nil
	}
	out := make([]core.TagValue, 0, len(dcn.MonitoredItems))
	for _, item := range dcn.MonitoredItems {
		if item == nil {
			continue
		}
		tag, ok := handleToTag[item.ClientHandle]
		if !ok {
			continue
		}
		out = append(out, dataValueToTagValue(tag, item.Value))
	}
	return out
}

// dropClient 在订阅通道关闭或上报错误时丢掉对应会话，交给 reconnectLoop 重建。
// 只丢掉当前正在使用的那个客户端，避免关掉已经换上的新会话。
func (d *driverImpl) dropClient(c *opcua.Client) {
	if c == nil {
		return
	}
	d.mu.Lock()
	if d.client != c {
		d.mu.Unlock()
		return
	}
	d.client = nil
	d.nextConnect = time.Now().Add(d.reconnectDelay)
	d.lastError = "opcua subscription lost"
	d.lastTime = time.Now()
	d.mu.Unlock()
	// 通知协程还在跑，同步 Close 可能等它退出，形成自锁。放到外面关。
	go func() { _ = c.Close(context.Background()) }()
}

// Disconnect 优雅释放 Session 连接及订阅协程。停止后重连协程不再拨号。
func (d *driverImpl) Disconnect() error {
	d.mu.Lock()
	d.stopped = true
	d.mu.Unlock()
	d.stopOnce.Do(func() {
		if d.stopCh != nil {
			close(d.stopCh)
		}
	})

	d.connectMu.Lock()
	defer d.connectMu.Unlock()
	d.stopAllSubscriptions()

	d.mu.Lock()
	defer d.mu.Unlock()

	d.nextConnect = time.Time{}
	if d.client != nil {
		err := d.client.Close(context.Background())
		d.client = nil
		return err
	}
	return nil
}

// Status 获取实时网路连接与异常指标。
func (d *driverImpl) Status() core.DriverStatus {
	d.mu.Lock()
	defer d.mu.Unlock()

	connected := false
	if d.client != nil {
		connected = d.lastError == ""
	}

	statsCopy := make(map[string]int64, len(d.stats))
	for k, v := range d.stats {
		statsCopy[k] = v
	}

	return core.DriverStatus{
		Connected: connected,
		LastError: d.lastError,
		LastTime:  d.lastTime,
		Stats:     statsCopy,
	}
}

func (d *driverImpl) getOrConnect(ctx context.Context) (*opcua.Client, error) {
	d.mu.Lock()
	client := d.client
	d.mu.Unlock()

	if client != nil {
		return client, nil
	}

	if err := d.Connect(ctx); err != nil {
		return nil, err
	}

	d.mu.Lock()
	client = d.client
	d.mu.Unlock()

	if client == nil {
		return nil, errors.New("opcua client not connected")
	}
	return client, nil
}

// Browse 浏览指定的节点，返回其子节点。
func (d *driverImpl) Browse(ctx context.Context, nodeId string) ([]core.NodeItem, error) {
	client, err := d.getOrConnect(ctx)
	if err != nil {
		return nil, err
	}

	var id *ua.NodeID
	if nodeId == "" {
		id = ua.NewNumericNodeID(0, 85) // ObjectsFolder i=85
	} else {
		id, err = ua.ParseNodeID(nodeId)
		if err != nil {
			return nil, fmt.Errorf("invalid nodeId: %w", err)
		}
	}

	req := &ua.BrowseRequest{
		NodesToBrowse: []*ua.BrowseDescription{
			{
				NodeID:          id,
				BrowseDirection: ua.BrowseDirectionForward,
				ReferenceTypeID: ua.NewNumericNodeID(0, 33), // HierarchicalReferences i=33
				IncludeSubtypes: true,
				ResultMask:      uint32(ua.BrowseResultMaskAll),
			},
		},
	}

	resp, err := client.Browse(ctx, req)
	if err != nil {
		// 第一次失败，可能是连接空闲太久断开了，我们重连重试一次
		d.mu.Lock()
		if d.client != nil {
			_ = d.client.Close(ctx)
			d.client = nil
		}
		d.mu.Unlock()

		client, err = d.getOrConnect(ctx)
		if err != nil {
			return nil, fmt.Errorf("reconnect failed: %w", err)
		}
		resp, err = client.Browse(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("opcua browse retry failed: %w", err)
		}
	}

	if len(resp.Results) == 0 {
		return nil, nil
	}

	result := resp.Results[0]
	if result.StatusCode != ua.StatusOK {
		return nil, fmt.Errorf("browse failed with status: %v", result.StatusCode)
	}

	var items []core.NodeItem
	var varNodes []*ua.NodeID
	var varIdxs []int

	for _, ref := range result.References {
		refNodeID := ref.NodeID.NodeID
		if refNodeID == nil {
			continue
		}
		name := ""
		if ref.BrowseName != nil {
			name = ref.BrowseName.Name
		}
		if name == "" {
			name = refNodeID.String()
		}

		isFolder := ref.NodeClass != ua.NodeClassVariable
		nodeType := "string" // 默认值
		nodeIDStr := refNodeID.String()

		item := core.NodeItem{
			ID:          nodeIDStr,
			Name:        name,
			Folder:      isFolder,
			Type:        nodeType,
			AccessModes: []string{"read"},
			Configuration: map[string]interface{}{
				"nodeId":   nodeIDStr,
				"interval": 3000,
				"type":     nodeType,
			},
		}

		items = append(items, item)
		if !isFolder {
			// 必须通过 ParseNodeID 重新解析 NodeID，以清理从 ExpandedNodeID 中遗留的 mask 脏标志位（如 0x40 NamespaceURI 标志），
			// 否则在后续的 Read 请求中，脏 mask 会导致 OPC UA 服务端反序列化失败并直接断开连接 (EOF)。
			cleanNodeID, parseErr := ua.ParseNodeID(nodeIDStr)
			if parseErr == nil {
				varNodes = append(varNodes, cleanNodeID)
			} else {
				varNodes = append(varNodes, refNodeID)
			}
			varIdxs = append(varIdxs, len(items)-1)
		}
	}

	// 批量读取变量节点的数据类型
	if len(varNodes) > 0 {
		var readNodes []*ua.ReadValueID
		for _, n := range varNodes {
			readNodes = append(readNodes, &ua.ReadValueID{
				NodeID:      n,
				AttributeID: ua.AttributeIDDataType,
			})
		}
		readReq := &ua.ReadRequest{
			NodesToRead: readNodes,
		}
		readResp, err := client.Read(ctx, readReq)
		if err != nil {
			// 如果读取失败，也尝试重连重新读取一次
			d.mu.Lock()
			if d.client != nil {
				_ = d.client.Close(ctx)
				d.client = nil
			}
			d.mu.Unlock()

			client, err = d.getOrConnect(ctx)
			if err == nil {
				readResp, err = client.Read(ctx, readReq)
			}
		}

		if err == nil && len(readResp.Results) == len(varNodes) {
			for i, res := range readResp.Results {
				if res.Status == ua.StatusOK && res.Value != nil {
					var dtNodeID *ua.NodeID
					if id, ok := res.Value.Value().(*ua.NodeID); ok {
						dtNodeID = id
					} else if id, ok := res.Value.Value().(ua.NodeID); ok {
						dtNodeID = &id
					}

					if dtNodeID != nil {
						dataTypeStr := mapDataType(dtNodeID)
						idx := varIdxs[i]
						items[idx].Type = dataTypeStr
						items[idx].Configuration["type"] = dataTypeStr
					}
				}
			}
		}
	}

	return items, nil
}

func mapDataType(id *ua.NodeID) string {
	if id.Namespace() != 0 {
		return "string"
	}
	switch id.IntID() {
	case 1: // Boolean
		return "bool"
	case 2: // SByte
		return "int16"
	case 3: // Byte
		return "uint16"
	case 4: // Int16
		return "int16"
	case 5: // UInt16
		return "uint16"
	case 6: // Int32
		return "int32"
	case 7: // UInt32
		return "uint32"
	case 8: // Int64
		return "int64"
	case 9: // UInt64
		return "uint64"
	case 10: // Float
		return "float32"
	case 11: // Double
		return "float64"
	case 12: // String
		return "string"
	case 13: // DateTime
		return "string"
	case 15: // ByteString
		return "bytes"
	default:
		return "string"
	}
}
