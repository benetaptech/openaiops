package main

import (
	"fmt"
	"strings"
	"time"
)

// ============================================================================
// VMware 纳管：vCenter / vSphere ESXi 连接配置
//
// 与 DataSource / K8sCluster 同构：连接信息持久化在 ServerConfig（app_config），
// 密码静态加密，API 读取时掩码。采集结果落 PG(JSONB)，不依赖被纳管端安装 Agent。
// ============================================================================

// VMwareConnection 是一个 vCenter 或独立 ESXi 主机的连接定义。
type VMwareConnection struct {
	ID          string `json:"id"`                    // 连接 ID
	Name        string `json:"name"`                  // 显示名
	Type        string `json:"type"`                  // vcenter | esxi
	Host        string `json:"host"`                  // 主机名或 IP（不带 https://）
	Port        int    `json:"port,omitempty"`        // 默认 443
	Username    string `json:"username"`              // 只读账号即可（Administrator@vsphere.local / root）
	Password    string `json:"password,omitempty"`    // 掩码返回 / 静态加密存储
	InsecureTLS bool   `json:"insecure_tls,omitempty"` // 自签证书时勾选
	Datacenter  string `json:"datacenter,omitempty"`  // 可选：只采集指定数据中心
	IntervalSec int    `json:"interval_sec,omitempty"` // 采集周期，默认 300s
	Enabled     bool   `json:"enabled"`               // 是否参与定时采集
	CreatedAt   int64  `json:"created_at"`

	// 运行态字段（不持久化到连接定义，仅 API 展示）
	LastSyncAt int64  `json:"last_sync_at,omitempty"`
	LastError  string `json:"last_error,omitempty"`
	VMCount    int    `json:"vm_count,omitempty"`
}

// maskVMwareConnection 返回密码掩码后的副本，供浏览器展示。
func maskVMwareConnection(c VMwareConnection) VMwareConnection {
	c.Password = maskSecret(c.Password)
	return c
}

// validateVMwareConnection 校验连接定义，返回空串表示合法。
func validateVMwareConnection(c *VMwareConnection) string {
	c.Name = strings.TrimSpace(c.Name)
	c.Type = strings.ToLower(strings.TrimSpace(c.Type))
	c.Host = strings.TrimSpace(c.Host)
	c.Username = strings.TrimSpace(c.Username)
	c.Datacenter = strings.TrimSpace(c.Datacenter)

	// 容忍运维粘贴 https://host 这种写法
	c.Host = strings.TrimPrefix(strings.TrimPrefix(c.Host, "https://"), "http://")
	c.Host = strings.TrimRight(c.Host, "/")
	if i := strings.IndexAny(c.Host, "/:"); i > 0 {
		// host:port 拆开，端口单独采信
		h, p := c.Host[:i], c.Host[i+1:]
		if _, err := fmt.Sscanf(p, "%d", &c.Port); err == nil && c.Port > 0 {
			c.Host = h
		}
	}
	if c.Name == "" {
		return "名称必填"
	}
	switch c.Type {
	case "vcenter", "esxi":
	default:
		return "类型仅支持 vcenter / esxi"
	}
	if c.Host == "" {
		return "地址必填"
	}
	if c.Username == "" {
		return "用户名必填"
	}
	if c.Port == 0 {
		c.Port = 443
	}
	if c.Port < 1 || c.Port > 65535 {
		return "端口无效"
	}
	if c.IntervalSec == 0 {
		c.IntervalSec = 300
	}
	if c.IntervalSec < 60 {
		c.IntervalSec = 60
	}
	return ""
}

// vmwareSameEndpoint 判断改动是否仍指向同一端点 + 同一身份。
// 与 DataSource 口径一致：端点变了就必须重新输入密码，避免把已存凭据发给别的地址。
func vmwareSameEndpoint(a, b VMwareConnection) bool {
	norm := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	return norm(a.Type) == norm(b.Type) &&
		norm(a.Host) == norm(b.Host) &&
		a.Port == b.Port &&
		norm(a.Username) == norm(b.Username)
}

var errVMwareSecretRebind = fmt.Errorf("连接地址/类型/端口/用户已变更，请重新输入密码（已保存的密码只能用于原连接）")

// ---------------------------------------------------------------------------
// ConfigStore CRUD（持久化到 ServerConfig.VMwareConnections → app_config）
// ---------------------------------------------------------------------------

func (cs *ConfigStore) ListVMwareConnections() []VMwareConnection {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	return append([]VMwareConnection{}, cs.cfg.VMwareConnections...)
}

func (cs *ConfigStore) GetVMwareConnection(id string) (VMwareConnection, bool) {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	for _, c := range cs.cfg.VMwareConnections {
		if c.ID == id {
			return c, true
		}
	}
	return VMwareConnection{}, false
}

func (cs *ConfigStore) AddVMwareConnection(c VMwareConnection) (VMwareConnection, error) {
	cs.mu.Lock()
	if c.ID == "" {
		c.ID = termID()[:8]
	}
	if c.CreatedAt == 0 {
		c.CreatedAt = time.Now().Unix()
	}
	cs.cfg.VMwareConnections = append(cs.cfg.VMwareConnections, c)
	cs.mu.Unlock()
	return c, cs.save()
}

func (cs *ConfigStore) UpdateVMwareConnection(id string, updated VMwareConnection) error {
	cs.mu.Lock()
	found := false
	for i, c := range cs.cfg.VMwareConnections {
		if c.ID != id {
			continue
		}
		updated.ID = c.ID
		updated.CreatedAt = c.CreatedAt
		if updated.Password == "" || strings.Contains(updated.Password, "****") {
			if c.Password != "" && !vmwareSameEndpoint(c, updated) {
				cs.mu.Unlock()
				return errVMwareSecretRebind
			}
			updated.Password = c.Password
		}
		cs.cfg.VMwareConnections[i] = updated
		found = true
		break
	}
	cs.mu.Unlock()
	if !found {
		return fmt.Errorf("VMware 连接不存在")
	}
	return cs.save()
}

func (cs *ConfigStore) DeleteVMwareConnection(id string) error {
	cs.mu.Lock()
	kept := make([]VMwareConnection, 0, len(cs.cfg.VMwareConnections))
	for _, c := range cs.cfg.VMwareConnections {
		if c.ID != id {
			kept = append(kept, c)
		}
	}
	cs.cfg.VMwareConnections = kept
	cs.mu.Unlock()
	return cs.save()
}
