package main

import (
	"encoding/json"
	"net/http"
	"strings"
)

// ============================================================================
// VMware HTTP API
//   - /api/v1/admin/vmware/connections*  连接管理（admin，routeAllowed 前缀即管理员）
//   - /api/v1/vmware/list                清单查询（viewer+）
// ============================================================================

// GET /api/v1/admin/vmware/connections — 列出连接（密码掩码 + 运行态）
func (s *Server) handleVMwareConnectionList(w http.ResponseWriter, r *http.Request) {
	conns := s.cfg.ListVMwareConnections()
	out := make([]VMwareConnection, 0, len(conns))
	for _, c := range conns {
		out = append(out, s.enrichVMware(maskVMwareConnection(c)))
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": out})
}

// decodeVMwareBody 复用「新增/编辑」的同一套校验与密码保留逻辑。
func (s *Server) decodeVMwareBody(r *http.Request, existing *VMwareConnection) (VMwareConnection, string) {
	var c VMwareConnection
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		return c, Tr(r, "common.invalid_json")
	}
	if existing != nil {
		c.ID = existing.ID
		if c.CreatedAt == 0 {
			c.CreatedAt = existing.CreatedAt
		}
		if c.Password == "" || strings.Contains(c.Password, "****") {
			c.Password = existing.Password
		}
	}
	return c, validateVMwareConnection(&c)
}

// POST /api/v1/admin/vmware/connections
func (s *Server) handleVMwareConnectionCreate(w http.ResponseWriter, r *http.Request) {
	c, msg := s.decodeVMwareBody(r, nil)
	if msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	saved, err := s.cfg.AddVMwareConnection(c)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	actor, ip := s.actorIP(r)
	s.store.AddLog(LogEntry{Kind: KindOperation, Level: "info", Actor: actor, IP: ip,
		Message: "接入 VMware " + saved.Type + "：" + saved.Name + " (" + saved.Host + ")"})
	// 新建立即采一次，页面不用等下一个周期
	go s.syncVMwareConnection(saved)
	writeJSON(w, http.StatusOK, maskVMwareConnection(saved))
}

// PUT /api/v1/admin/vmware/connections/{id}
func (s *Server) handleVMwareConnectionUpdate(w http.ResponseWriter, r *http.Request) {
	old, ok := s.cfg.GetVMwareConnection(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "连接不存在"})
		return
	}
	c, msg := s.decodeVMwareBody(r, &old)
	if msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	if (c.Password == "" || strings.Contains(c.Password, "****")) && !vmwareSameEndpoint(old, c) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errVMwareSecretRebind.Error()})
		return
	}
	if err := s.cfg.UpdateVMwareConnection(old.ID, c); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	vmwareLastSync.Delete(old.ID)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

// DELETE /api/v1/admin/vmware/connections/{id} — 同时清掉内存与 PG 清单
func (s *Server) handleVMwareConnectionDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.cfg.DeleteVMwareConnection(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.vmware.remove(id)
	vmwareLastSync.Delete(id)
	if s.pg != nil {
		s.pg.deleteVMwareInventory(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

// POST /api/v1/admin/vmware/connections/test — 测试提交中的配置（未保存）
func (s *Server) handleVMwareConnectionTest(w http.ResponseWriter, r *http.Request) {
	c, msg := s.decodeVMwareBody(r, nil)
	if msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	ver, err := testVMwareConnection(c)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": ver})
}

// POST /api/v1/admin/vmware/connections/{id}/sync — 手动同步（忽略周期）
func (s *Server) handleVMwareConnectionSync(w http.ResponseWriter, r *http.Request) {
	c, ok := s.cfg.GetVMwareConnection(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "连接不存在"})
		return
	}
	if err := s.syncVMwareNow(c); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	inv, _ := s.vmware.get(c.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "vms": len(inv.VMs), "hosts": len(inv.Hosts), "updated_at": inv.UpdatedAt,
	})
}

// GET /api/v1/vmware/list — 合并所有启用连接的清单；?connection= 只看一个
func (s *Server) handleVMwareList(w http.ResponseWriter, r *http.Request) {
	var rows []map[string]any
	var err error
	if s.pg != nil {
		rows, err = s.pg.getAllVMwareInventories()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "查询 VMware 清单失败"})
			return
		}
	} else {
		for _, inv := range s.vmware.getAll() {
			rows = append(rows, map[string]any{
				"connection_id": inv.ConnectionID, "connection_name": inv.ConnectionName,
				"type": inv.Type, "datacenter": inv.Datacenter,
				"vm_count": len(inv.VMs), "host_count": len(inv.Hosts),
				"vms": inv.VMs, "hosts": inv.Hosts, "last_error": inv.Error,
				"updated_at": inv.UpdatedAt,
			})
		}
	}
	// PG 里可能有已删除连接的残留行：只展示仍存在的连接
	conns := s.cfg.ListVMwareConnections()
	known := map[string]bool{}
	for _, c := range conns {
		known[c.ID] = true
	}
	only := r.URL.Query().Get("connection")
	filtered := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		id, _ := row["connection_id"].(string)
		if !known[id] || (only != "" && id != only) {
			continue
		}
		filtered = append(filtered, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"inventories": filtered})
}

// 供其它模块复用的便捷方法（例如后续 AI/拓扑取数）。
func (s *Server) VMwareInventoryOf(id string) (VMwareInventory, bool) { return s.vmware.get(id) }
