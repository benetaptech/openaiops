package main

import (
	"encoding/json"
	"log/slog"
	"sync"
)

// ============================================================================
// VMware 清单缓存 + PG 持久化（与 Hyper-V 同构：每连接一份整快照 JSONB）
// ============================================================================

type vmwareStore struct {
	mu   sync.RWMutex
	inv  map[string]*VMwareInventory // connection_id → latest inventory
}

func newVMwareStore() *vmwareStore {
	return &vmwareStore{inv: map[string]*VMwareInventory{}}
}

func (v *vmwareStore) put(inv VMwareInventory) {
	v.mu.Lock()
	defer v.mu.Unlock()
	cp := inv
	v.inv[inv.ConnectionID] = &cp
}

func (v *vmwareStore) get(id string) (VMwareInventory, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	inv, ok := v.inv[id]
	if !ok || inv == nil {
		return VMwareInventory{}, false
	}
	return *inv, true
}

func (v *vmwareStore) getAll() []VMwareInventory {
	v.mu.RLock()
	defer v.mu.RUnlock()
	out := make([]VMwareInventory, 0, len(v.inv))
	for _, inv := range v.inv {
		out = append(out, *inv)
	}
	return out
}

func (v *vmwareStore) remove(id string) {
	v.mu.Lock()
	delete(v.inv, id)
	v.mu.Unlock()
}

// ---------------------------------------------------------------------------
// pgStore：表结构由 migrateBootstrap 中的 CREATE TABLE IF NOT EXISTS 建立
// ---------------------------------------------------------------------------

func (p *pgStore) upsertVMwareInventory(inv VMwareInventory) {
	if p == nil || p.db == nil {
		return
	}
	hosts, _ := json.Marshal(inv.Hosts)
	vms, _ := json.Marshal(inv.VMs)
	_, err := p.db.Exec(`
		INSERT INTO vmware_inventory(connection_id, connection_name, conn_type, datacenter,
		                             host_count, vm_count, hosts, snapshot, last_error, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9, NOW())
		ON CONFLICT (connection_id) DO UPDATE SET
		  connection_name=EXCLUDED.connection_name, conn_type=EXCLUDED.conn_type,
		  datacenter=EXCLUDED.datacenter, host_count=EXCLUDED.host_count,
		  vm_count=EXCLUDED.vm_count, hosts=EXCLUDED.hosts, snapshot=EXCLUDED.snapshot,
		  last_error=EXCLUDED.last_error, updated_at=NOW()`,
		inv.ConnectionID, inv.ConnectionName, inv.Type, inv.Datacenter,
		len(inv.Hosts), len(inv.VMs), string(hosts), string(vms), inv.Error)
	if err != nil {
		slog.Warn("VMware 清单入库失败", "conn", inv.ConnectionID, "err", err)
	}
}

func (p *pgStore) getAllVMwareInventories() ([]map[string]any, error) {
	rows, err := p.db.Query(`
		SELECT connection_id, connection_name, conn_type, COALESCE(datacenter,''),
		       COALESCE(host_count,0), COALESCE(vm_count,0),
		       COALESCE(snapshot,'[]'::jsonb)::text, COALESCE(hosts,'[]'::jsonb)::text,
		       COALESCE(last_error,''),
		       EXTRACT(EPOCH FROM updated_at)::bigint
		FROM vmware_inventory ORDER BY connection_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, name, typ, dc, snap, hostsRaw, lastErr string
		var hostCount, vmCount int
		var updated int64
		if err := rows.Scan(&id, &name, &typ, &dc, &hostCount, &vmCount, &snap, &hostsRaw, &lastErr, &updated); err != nil {
			return nil, err
		}
		var vms []VMwareVM
		_ = json.Unmarshal([]byte(snap), &vms)
		var hosts []VMwareHost
		_ = json.Unmarshal([]byte(hostsRaw), &hosts)
		out = append(out, map[string]any{
			"connection_id": id, "connection_name": name, "type": typ,
			"datacenter": dc, "host_count": hostCount, "vm_count": vmCount,
			"vms": vms, "hosts": hosts, "last_error": lastErr, "updated_at": updated,
		})
	}
	return out, rows.Err()
}

func (p *pgStore) deleteVMwareInventory(id string) {
	if p == nil || p.db == nil {
		return
	}
	if _, err := p.db.Exec(`DELETE FROM vmware_inventory WHERE connection_id=$1`, id); err != nil {
		slog.Warn("删除 VMware 清单失败", "conn", id, "err", err)
	}
}
