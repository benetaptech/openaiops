package main

import (
	"log/slog"
	"sort"
	"sync"
	"time"
)

// ============================================================================
// VMware 定时采集器：服务端直接连 vCenter / ESXi，不依赖 Agent。
// 每 30s 检查一次哪些连接到了同步周期；单连接采集串行、多连接并发（上限 4）。
// ============================================================================

func (s *Server) runVMwareCollector() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	// 启动即采一次，不等第一个 tick
	s.syncAllVMware()
	for {
		select {
		case <-t.C:
			s.syncAllVMware()
		}
	}
}

// vmwareLastSync 记录每个连接的上次采集时间（运行态，不持久化）
var vmwareLastSync sync.Map // connection_id → time.Time

func (s *Server) syncAllVMware() {
	conns := s.cfg.ListVMwareConnections()
	if len(conns) == 0 {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, c := range conns {
		if !c.Enabled || c.Password == "" {
			continue
		}
		interval := time.Duration(c.IntervalSec) * time.Second
		if interval < time.Minute {
			interval = 5 * time.Minute
		}
		if last, ok := vmwareLastSync.Load(c.ID); ok {
			if lt, ok := last.(time.Time); ok && time.Since(lt) < interval {
				continue
			}
		}
		wg.Add(1)
		go func(c VMwareConnection) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			s.syncVMwareConnection(c)
		}(c)
	}
	wg.Wait()
}

func (s *Server) syncVMwareConnection(c VMwareConnection) {
	vmwareLastSync.Store(c.ID, time.Now())
	hosts, vms, err := collectVMware(c)
	inv := VMwareInventory{
		ConnectionID:   c.ID,
		ConnectionName: c.Name,
		Type:           c.Type,
		Datacenter:     c.Datacenter,
		Hosts:          hosts,
		VMs:            vms,
		UpdatedAt:      time.Now().Unix(),
	}
	if err != nil {
		// 采集失败保留上一份清单，只把错误写到运行态，界面能区分「无 VM」与「采不到」
		if old, ok := s.vmware.get(c.ID); ok {
			inv.Hosts, inv.VMs = old.Hosts, old.VMs
		}
		inv.Error = err.Error()
		slog.Warn("VMware 采集失败", "conn", c.ID, "name", c.Name, "err", err)
	} else {
		// 稳定排序，避免前端每次刷新顺序跳动
		sort.Slice(inv.Hosts, func(i, j int) bool { return inv.Hosts[i].Name < inv.Hosts[j].Name })
		sort.Slice(inv.VMs, func(i, j int) bool { return inv.VMs[i].Name < inv.VMs[j].Name })
		slog.Info("VMware 采集完成", "conn", c.ID, "name", c.Name, "hosts", len(hosts), "vms", len(vms))
	}
	s.vmware.put(inv)
	if s.pg != nil {
		s.pg.upsertVMwareInventory(inv)
	}
}

// syncVMwareNow 手动同步（API 调用），忽略周期节流。
func (s *Server) syncVMwareNow(c VMwareConnection) error {
	vmwareLastSync.Delete(c.ID)
	s.syncVMwareConnection(c)
	if inv, ok := s.vmware.get(c.ID); ok && inv.Error != "" {
		return &vmwareSyncError{inv.Error}
	}
	return nil
}

type vmwareSyncError struct{ msg string }

func (e *vmwareSyncError) Error() string { return e.msg }

// enrichVMware 为 API 响应补充运行态字段（上次同步 / 错误 / VM 数）。
func (s *Server) enrichVMware(c VMwareConnection) VMwareConnection {
	if inv, ok := s.vmware.get(c.ID); ok {
		c.LastSyncAt = inv.UpdatedAt
		c.LastError = inv.Error
		c.VMCount = len(inv.VMs)
	}
	if last, ok := vmwareLastSync.Load(c.ID); ok {
		if lt, ok := last.(time.Time); ok && c.LastSyncAt == 0 {
			c.LastSyncAt = lt.Unix()
		}
	}
	return c
}
