package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ============================================================================
// VMware 采集客户端（仅用标准库）
//   - vCenter：vSphere Automation REST（/rest/com/vmware/cis/session + /rest/vcenter/*）
//   - 独立 ESXi：vSphere Web Services SOAP（/sdk，RetrievePropertiesEx）
// 两者都只需要只读账号；不在被纳管端安装任何 Agent。
// ============================================================================

// VMwareVM 是一台 vSphere 虚拟机（vCenter 与 ESXi 统一后的形态）。
type VMwareVM struct {
	ID          string   `json:"id"`                      // MoRef（vm-123）或 UUID
	UUID        string   `json:"uuid,omitempty"`
	Name        string   `json:"name"`
	HostName    string   `json:"host_name,omitempty"`     // 所在 ESXi 主机
	PowerState  string   `json:"power_state"`             // POWERED_ON / POWERED_OFF / SUSPENDED
	GuestOS     string   `json:"guest_os,omitempty"`
	IPAddresses []string `json:"ip_addresses,omitempty"`
	Hostname    string   `json:"hostname,omitempty"`      // Guest 内部主机名
	CPUPercent  float64  `json:"cpu_percent,omitempty"` // vCenter：可用时给出百分比
	CPUMHz      float64  `json:"cpu_mhz,omitempty"`      // ESXi：quickStats 返回 MHz（best-effort）
	CPUCount    int      `json:"cpu_count,omitempty"`
	MemoryMB    int      `json:"memory_mb,omitempty"`     // 配置内存
	UsedMemMB   int      `json:"used_mem_mb,omitempty"`   // 活动内存（best-effort）
	ToolsStatus string   `json:"tools_status,omitempty"`
}

// VMwareHost 是一台 ESXi 主机。
type VMwareHost struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	ConnectionState string `json:"connection_state,omitempty"`
	PowerState      string `json:"power_state,omitempty"`
}

// VMwareInventory 是一次采集的完整结果（一个连接一份）。
type VMwareInventory struct {
	ConnectionID   string       `json:"connection_id"`
	ConnectionName string       `json:"connection_name"`
	Type           string       `json:"type"`
	Datacenter     string       `json:"datacenter,omitempty"`
	Hosts          []VMwareHost `json:"hosts,omitempty"`
	VMs            []VMwareVM   `json:"vms"`
	UpdatedAt      int64        `json:"updated_at"`
	Error          string       `json:"error,omitempty"`
}

// vmwareHTTPClient 返回带 SSRF 拨号守卫的客户端；自签证书连接单独放开校验（显式勾选）。
func vmwareHTTPClient(c VMwareConnection) *http.Client {
	tr := guardedTransport().Clone()
	if c.InsecureTLS {
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{}
		} else {
			tr.TLSClientConfig = tr.TLSClientConfig.Clone()
		}
		// #nosec G402 -- 运维显式勾选 insecure_tls，用于内网自签证书
		tr.TLSClientConfig.InsecureSkipVerify = true
	}
	return &http.Client{Timeout: 45 * time.Second, Transport: tr}
}

func vmwareBaseURL(c VMwareConnection) string {
	port := c.Port
	if port == 0 {
		port = 443
	}
	return fmt.Sprintf("https://%s:%d", strings.TrimRight(c.Host, "/"), port)
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// ---------------------------------------------------------------------------
// vCenter REST
// ---------------------------------------------------------------------------

type vcSessionResp struct {
	Value string `json:"value"`
}

type vcListResp[T any] struct {
	Value []T `json:"value"`
}

type vcVM struct {
	VM           string  `json:"vm"`
	Name         string  `json:"name"`
	PowerState   string  `json:"power_state"`
	CPUCount     int     `json:"cpu_count"`
	MemoryMB     int64   `json:"memory_size_MiB"`
	Host         string  `json:"host"`
	GuestOS      string  `json:"guest_OS"`
	VMHomeHost   string  `json:"vm_home_host,omitempty"`
}

type vcHost struct {
	Host            string `json:"host"`
	Name            string `json:"name"`
	ConnectionState string `json:"connection_state"`
	PowerState      string `json:"power_state"`
}

type vcGuestIdentity struct {
	DNSName     string   `json:"dns_name"`
	IPAddresses []string `json:"ip_addresses"`
	FullName    string   `json:"full_name"`
}

type vcenterClient struct {
	conn   VMwareConnection
	client *http.Client
	base   string
	token  string
}

func newVcenterClient(c VMwareConnection) *vcenterClient {
	return &vcenterClient{conn: c, client: vmwareHTTPClient(c), base: vmwareBaseURL(c)}
}

func (v *vcenterClient) do(method, path string, body []byte, withSession bool) ([]byte, error) {
	req, err := http.NewRequest(method, v.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if withSession && v.token != "" {
		req.Header.Set("vmware-api-session-id", v.token)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 400 {
			msg = msg[:400]
		}
		return nil, fmt.Errorf("vCenter %s %s: HTTP %d: %s", method, path, resp.StatusCode, msg)
	}
	return raw, nil
}

func (v *vcenterClient) login() error {
	req, err := http.NewRequest(http.MethodPost, v.base+"/rest/com/vmware/cis/session", nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(v.conn.Username, v.conn.Password)
	resp, err := v.client.Do(req)
	if err != nil {
		return fmt.Errorf("连接 vCenter 失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("vCenter 登录失败: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var s vcSessionResp
	if err := json.Unmarshal(raw, &s); err != nil || s.Value == "" {
		return fmt.Errorf("vCenter 登录响应无 session id")
	}
	v.token = s.Value
	return nil
}

func (v *vcenterClient) logout() {
	if v.token == "" {
		return
	}
	req, err := http.NewRequest(http.MethodDelete, v.base+"/rest/com/vmware/cis/session", nil)
	if err != nil {
		return
	}
	req.Header.Set("vmware-api-session-id", v.token)
	resp, err := v.client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

// collect 返回 vCenter 的主机与 VM 清单。identity 接口逐台调用，量大时稍慢，但
// 只在低频周期（默认 5 分钟）跑一次，且失败只降级该台 VM 的 IP/主机名。
func (v *vcenterClient) collect() ([]VMwareHost, []VMwareVM, error) {
	if err := v.login(); err != nil {
		return nil, nil, err
	}
	defer v.logout()

	hostRaw, err := v.do(http.MethodGet, "/rest/vcenter/host", nil, true)
	if err != nil {
		return nil, nil, err
	}
	var hostResp vcListResp[vcHost]
	if err := json.Unmarshal(hostRaw, &hostResp); err != nil {
		return nil, nil, fmt.Errorf("解析 vCenter 主机清单失败: %w", err)
	}
	hosts := make([]VMwareHost, 0, len(hostResp.Value))
	hostNames := make(map[string]string, len(hostResp.Value))
	for _, h := range hostResp.Value {
		hosts = append(hosts, VMwareHost{ID: h.Host, Name: h.Name, ConnectionState: h.ConnectionState, PowerState: h.PowerState})
		hostNames[h.Host] = h.Name
	}

	vmRaw, err := v.do(http.MethodGet, "/rest/vcenter/vm", nil, true)
	if err != nil {
		return nil, nil, err
	}
	var vmResp vcListResp[vcVM]
	if err := json.Unmarshal(vmRaw, &vmResp); err != nil {
		return nil, nil, fmt.Errorf("解析 vCenter VM 清单失败: %w", err)
	}
	vms := make([]VMwareVM, 0, len(vmResp.Value))
	for _, x := range vmResp.Value {
		vm := VMwareVM{
			ID: x.VM, Name: x.Name, PowerState: x.PowerState,
			CPUCount: x.CPUCount, MemoryMB: int(x.MemoryMB),
			GuestOS: x.GuestOS, HostName: hostNames[x.Host],
		}
		// Guest identity（IP / 内部主机名）：best-effort，失败不丢整台 VM。
		idRaw, err := v.do(http.MethodGet, "/rest/vcenter/vm/"+url.PathEscape(x.VM)+"/guest/identity", nil, true)
		if err == nil {
			var ir struct {
				Value vcGuestIdentity `json:"value"`
			}
			if json.Unmarshal(idRaw, &ir) == nil {
				vm.IPAddresses = ir.Value.IPAddresses
				vm.Hostname = ir.Value.DNSName
				if vm.GuestOS == "" {
					vm.GuestOS = ir.Value.FullName
				}
			}
		}
		vms = append(vms, vm)
	}
	return hosts, vms, nil
}

// ---------------------------------------------------------------------------
// 独立 ESXi SOAP（vim25）
// ---------------------------------------------------------------------------

type vimRef struct{ Type, Value string }

func (r *vimRef) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	for _, a := range start.Attr {
		if a.Name.Local == "type" {
			r.Type = a.Value
		}
	}
	var s string
	if err := d.DecodeElement(&s, &start); err != nil {
		return err
	}
	r.Value = s
	return nil
}

type vimServiceContent struct {
	RootFolder        vimRef `xml:"rootFolder"`
	PropertyCollector vimRef `xml:"propertyCollector"`
	SessionManager    vimRef `xml:"sessionManager"`
	About             struct {
		Version string `xml:"version"`
		Name    string `xml:"name"`
	} `xml:"about"`
}

type vimProp struct {
	Name string `xml:"name"`
	Val  string `xml:"val"`
}

type vimObjectContent struct {
	Obj   vimRef    `xml:"obj"`
	Props []vimProp `xml:"propSet"`
}

type vimRetrieveResult struct {
	Objects   []vimObjectContent `xml:"objects"`
	Truncated bool               `xml:"truncated"`
}

type soapFault struct {
	FaultCode   string `xml:"faultcode"`
	FaultString string `xml:"faultstring"`
	Detail      string `xml:"detail"`
}

type soapBody struct {
	Fault *soapFault `xml:"Fault"`
	ServiceContent struct {
		Returnval vimServiceContent `xml:"returnval"`
	} `xml:"RetrieveServiceContentResponse"`
	Retrieve struct {
		Returnval vimRetrieveResult `xml:"returnval"`
	} `xml:"RetrievePropertiesExResponse"`
}

type esxiClient struct {
	conn            VMwareConnection
	client          *http.Client
	base            string
	service         vimServiceContent
	cookie          string
}

func newESXiClient(c VMwareConnection) *esxiClient {
	return &esxiClient{conn: c, client: vmwareHTTPClient(c), base: vmwareBaseURL(c) + "/sdk"}
}

func (e *esxiClient) soap(body string) ([]byte, error) {
	env := `<?xml version="1.0" encoding="UTF-8"?>` +
		`<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:vim25="urn:vim25">` +
		`<soapenv:Header><vim25:vc soapenv:mustUnderstand="1">urn:vim25</vim25:vc></soapenv:Header>` +
		`<soapenv:Body>` + body + `</soapenv:Body></soapenv:Envelope>`
	req, err := http.NewRequest(http.MethodPost, e.base, strings.NewReader(env))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "text/xml; charset=utf-8")
	req.Header.Set("SOAPAction", "urn:vim25/Internal")
	if e.cookie != "" {
		req.Header.Set("Cookie", e.cookie)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// Login 响应通过 Set-Cookie 下发 vmware_soap_session，后续调用必须带上。
	if ck := resp.Header.Get("Set-Cookie"); ck != "" {
		if i := strings.Index(ck, "vmware_soap_session="); i >= 0 {
			session := ck[i:]
			if j := strings.IndexByte(session, ';'); j > 0 {
				session = session[:j]
			}
			e.cookie = session
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	var out soapBody
	if err := xml.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("ESXi SOAP 响应解析失败: %w", err)
	}
	if out.Fault != nil {
		return nil, fmt.Errorf("ESXi SOAP 错误: %s %s", out.Fault.FaultString, out.Fault.Detail)
	}
	return raw, nil
}

func (e *esxiClient) login() error {
	raw, err := e.soap(`<RetrieveServiceContent xmlns="urn:vim25"><_this type="ServiceInstance">ServiceInstance</_this></RetrieveServiceContent>`)
	if err != nil {
		return fmt.Errorf("读取 ESXi ServiceContent 失败: %w", err)
	}
	var out soapBody
	if err := xml.Unmarshal(raw, &out); err != nil {
		return err
	}
	e.service = out.ServiceContent.Returnval
	if e.service.SessionManager.Value == "" {
		e.service.SessionManager.Value = "ha-sessionmgr"
	}
	if e.service.PropertyCollector.Value == "" {
		e.service.PropertyCollector.Value = "ha-property-collector"
	}
	if e.service.RootFolder.Value == "" {
		e.service.RootFolder.Value = "group-d1"
	}
	loginBody := `<Login xmlns="urn:vim25"><_this type="` + xmlEscape(e.service.SessionManager.Type) + `">` +
		xmlEscape(e.service.SessionManager.Value) + `</_this><userName>` + xmlEscape(e.conn.Username) +
		`</userName><password>` + xmlEscape(e.conn.Password) + `</password><locale>en</locale></Login>`
	raw, err = e.soap(loginBody)
	if err != nil {
		return fmt.Errorf("ESXi 登录失败: %w", err)
	}
	// vmware_soap_session cookie 由 Login 响应头下发；部分版本仅 body 返回会话密钥，
	// 后续请求不强制带 cookie 也能工作，所以 cookie 缺失不算失败。
	return nil
}

func (e *esxiClient) retrieve(objType string, paths []string) ([]vimObjectContent, error) {
	var b strings.Builder
	b.WriteString(`<RetrievePropertiesEx xmlns="urn:vim25"><_this type="PropertyCollector">`)
	b.WriteString(xmlEscape(e.service.PropertyCollector.Value))
	b.WriteString(`</_this><specSet><propSet><type>` + xmlEscape(objType) + `</type>`)
	for _, p := range paths {
		b.WriteString(`<pathSet>` + xmlEscape(p) + `</pathSet>`)
	}
	b.WriteString(`</propSet><objectSet><obj type="Folder">`)
	b.WriteString(xmlEscape(e.service.RootFolder.Value))
	b.WriteString(`</obj><skip>false</skip><recurse>true</recurse></objectSet></specSet>`)
	b.WriteString(`<options><maxObjects>100000</maxObjects></options></RetrievePropertiesEx>`)
	raw, err := e.soap(b.String())
	if err != nil {
		return nil, err
	}
	var out soapBody
	if err := xml.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out.Retrieve.Returnval.Objects, nil
}

func propMap(p []vimProp) map[string]string {
	m := make(map[string]string, len(p))
	for _, x := range p {
		m[x.Name] = strings.TrimSpace(x.Val)
	}
	return m
}

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

func atof(s string) float64 {
	f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f
}

func splitCommaUnique(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func (e *esxiClient) collect() ([]VMwareHost, []VMwareVM, error) {
	if err := e.login(); err != nil {
		return nil, nil, err
	}
	hostObjs, err := e.retrieve("HostSystem", []string{"name", "runtime.connectionState", "runtime.powerState"})
	if err != nil {
		return nil, nil, err
	}
	hosts := make([]VMwareHost, 0, len(hostObjs))
	hostNames := make(map[string]string, len(hostObjs))
	for _, o := range hostObjs {
		m := propMap(o.Props)
		name := m["name"]
		if name == "" {
			continue
		}
		hosts = append(hosts, VMwareHost{
			ID: o.Obj.Value, Name: name,
			ConnectionState: m["runtime.connectionState"], PowerState: m["runtime.powerState"],
		})
		hostNames[o.Obj.Value] = name
	}

	vmObjs, err := e.retrieve("VirtualMachine", []string{
		"name", "config.uuid", "config.guestId", "guest.ipAddress", "guest.hostName",
		"runtime.powerState", "runtime.host", "summary.config.numCpu",
		"summary.config.memorySizeMB", "summary.quickStats.guestMemoryUsage",
		"summary.quickStats.overallCpuUsage", "guest.toolsStatus",
	})
	if err != nil {
		return nil, nil, err
	}
	vms := make([]VMwareVM, 0, len(vmObjs))
	for _, o := range vmObjs {
		m := propMap(o.Props)
		name := m["name"]
		if name == "" {
			continue
		}
		memMB := atoi(m["summary.config.memorySizeMB"])
		usedMB := atoi(m["summary.quickStats.guestMemoryUsage"])
		cpuMHz := atof(m["summary.quickStats.overallCpuUsage"])
		vms = append(vms, VMwareVM{
			ID:          o.Obj.Value,
			UUID:        m["config.uuid"],
			Name:        name,
			HostName:    hostNames[m["runtime.host"]],
			PowerState:  m["runtime.powerState"],
			GuestOS:     m["config.guestId"],
			Hostname:    m["guest.hostName"],
			IPAddresses: splitCommaUnique(m["guest.ipAddress"]),
			CPUCount:    atoi(m["summary.config.numCpu"]),
			MemoryMB:    memMB,
			UsedMemMB:   usedMB,
			CPUMHz:      cpuMHz,
			ToolsStatus: m["guest.toolsStatus"],
		})
	}
	return hosts, vms, nil
}

// ---------------------------------------------------------------------------
// 统一入口
// ---------------------------------------------------------------------------

func collectVMware(c VMwareConnection) ([]VMwareHost, []VMwareVM, error) {
	if strings.EqualFold(c.Type, "esxi") {
		return newESXiClient(c).collect()
	}
	return newVcenterClient(c).collect()
}

// testVMwareConnection 只登录 + 拉一页清单，用于「测试连接」按钮。
func testVMwareConnection(c VMwareConnection) (string, error) {
	if strings.EqualFold(c.Type, "esxi") {
		e := newESXiClient(c)
		if err := e.login(); err != nil {
			return "", err
		}
		ver := e.service.About.Version
		if ver == "" {
			ver = "ESXi SOAP OK"
		}
		return ver, nil
	}
	v := newVcenterClient(c)
	if err := v.login(); err != nil {
		return "", err
	}
	defer v.logout()
	raw, err := v.do(http.MethodGet, "/rest/vcenter/vm?~page=1&~size=1", nil, true)
	if err != nil {
		return "", err
	}
	var r vcListResp[vcVM]
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", err
	}
	return fmt.Sprintf("vCenter REST OK · %d VM(第1页)", len(r.Value)), nil
}
