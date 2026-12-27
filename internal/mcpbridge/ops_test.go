package mcpbridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"cogitor-iot-platform/internal/auth"
	"cogitor-iot-platform/internal/config"
	"cogitor-iot-platform/internal/models"
	"cogitor-iot-platform/internal/services"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeCoAPSink stands in for the CoAP server: it reports a fixed status.
type fakeCoAPSink struct{ st models.CoAPStatus }

func (f *fakeCoAPSink) DeliverDownlink(*models.Device, string, string, []byte) bool { return false }
func (f *fakeCoAPSink) DropDevice(int64)                                            {}
func (f *fakeCoAPSink) Status() models.CoAPStatus                                   { return f.st }

// fakeOpsPub accepts every publish so OTA cancel can reach the downlink path.
type fakeOpsPub struct{}

func (fakeOpsPub) Publish(string, byte, bool, []byte) error          { return nil }
func (fakeOpsPub) Connected() bool                                   { return true }
func (fakeOpsPub) PublishToUser(string, string, byte, []byte) error  { return nil }
func (fakeOpsPub) PublishToDevice(int64, string, byte, []byte) error { return nil }

func TestCoAPStatusAndConnectionAreAccountScoped(t *testing.T) {
	plat, accID, devID := newTestPlatform(t)
	ctx := context.Background()
	foreignAcc := accID + 1
	plat.CoAP = &fakeCoAPSink{st: models.CoAPStatus{
		Listening: true,
		Clients: []models.CoAPClient{
			{DevicePK: devID, AccountID: accID, DeviceID: "srv1", Remote: "10.0.0.5:5683"},
			{DevicePK: 999, AccountID: foreignAcc, DeviceID: "foreign", Remote: "10.9.9.9:5683"},
		},
		Events: []models.CoAPEvent{
			{AccountID: accID, Level: "info", Kind: "connect", Device: "srv1"},
			{AccountID: foreignAcc, Level: "info", Kind: "connect", Device: "foreign"},
		},
	}}

	op := NewLocal(plat, models.RoleOperator, accID, "main")
	out, err := op.CoAPStatus(ctx)
	if err != nil {
		t.Fatalf("coap status: %v", err)
	}
	st := out.(models.CoAPStatus)
	if !st.Listening || len(st.Clients) != 1 || st.Clients[0].DevicePK != devID {
		t.Fatalf("own account should see only its CoAP client, got %+v", st.Clients)
	}
	if len(st.Events) != 1 || st.ClientCount != 1 {
		t.Fatalf("own account should see only its CoAP events/count, got events=%d count=%d", len(st.Events), st.ClientCount)
	}

	// The device detail reports the live CoAP session in the connection block.
	detail, err := op.GetDevice(ctx, devID)
	if err != nil {
		t.Fatalf("get device: %v", err)
	}
	conn := detail.(map[string]any)["connection"].(map[string]any)
	sess, ok := conn["coap_session"].(*models.CoAPClient)
	if !ok || sess == nil || sess.Remote != "10.0.0.5:5683" {
		t.Fatalf("connection.coap_session missing or wrong: %#v", conn["coap_session"])
	}
	if _, ok := conn["coap_port"]; !ok {
		t.Error("connection.coap_port missing")
	}
	if _, ok := conn["note"].(string); !ok {
		t.Error("connection.note missing")
	}

	// Another account cannot read the device, and sees none of its sessions.
	other := NewLocal(plat, models.RoleOperator, foreignAcc, "other")
	if _, err := other.GetDevice(ctx, devID); err == nil {
		t.Error("foreign account must not read device")
	}
	otherOut, _ := other.CoAPStatus(ctx)
	for _, c := range otherOut.(models.CoAPStatus).Clients {
		if c.DevicePK == devID {
			t.Error("foreign account must not see the device's CoAP session")
		}
	}
}

func TestDTLSCredentialsOnlyOnCreateAndRotate(t *testing.T) {
	plat, accID, _ := newTestPlatform(t)
	ctx := context.Background()
	plat.Cfg.CoAP = config.CoAPConfig{Enabled: true, Addr: ":5683", DTLSAddr: ":5684"}
	op := NewLocal(plat, models.RoleOperator, accID, "main")

	createdAny, err := op.CreateDevice(ctx, services.DeviceInput{ProductID: "host", DeviceID: "dtls1"})
	if err != nil {
		t.Fatalf("create device: %v", err)
	}
	created := createdAny.(map[string]any)
	dev := created["device"].(*models.Device)
	creds := created["credentials"].(*models.DeviceCredentials)
	if creds.DTLS == nil {
		t.Fatal("create must return the dtls block when CoAP is enabled")
	}
	if creds.DTLS.Identity != "host.dtls1" {
		t.Errorf("identity = %q, want host.dtls1", creds.DTLS.Identity)
	}
	// The PSK is the SHA-256 the server stores as access_token_hash.
	if creds.DTLS.PSK != auth.HashToken(creds.AccessToken) {
		t.Error("PSK must equal HashToken(access token)")
	}
	if creds.DTLS.DTLSPort != 5684 || creds.DTLS.UDPPort != 5683 {
		t.Errorf("ports = udp %d dtls %d", creds.DTLS.UDPPort, creds.DTLS.DTLSPort)
	}
	if creds.DTLS.URI != "coaps://"+creds.BrokerHost+":5684" {
		t.Errorf("uri = %q", creds.DTLS.URI)
	}

	rotAny, err := op.RotateDeviceToken(ctx, dev.ID, false)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	rotated := rotAny.(*models.DeviceCredentials)
	if rotated.DTLS == nil || rotated.DTLS.PSK != auth.HashToken(rotated.AccessToken) || rotated.DTLS.PSK == creds.DTLS.PSK {
		t.Fatal("rotate must return a fresh PSK matching the new token")
	}

	// Plain device reads never expose the key.
	detail, err := op.GetDevice(ctx, dev.ID)
	if err != nil {
		t.Fatalf("get device: %v", err)
	}
	if _, leaked := detail.(map[string]any)["dtls"]; leaked {
		t.Error("device detail must not carry dtls credentials")
	}

	// With CoAP disabled there is no DTLS identity to hand out.
	plat.Cfg.CoAP.Enabled = false
	createdAny, err = op.CreateDevice(ctx, services.DeviceInput{ProductID: "host", DeviceID: "dtls2"})
	if err != nil {
		t.Fatalf("create device: %v", err)
	}
	if createdAny.(map[string]any)["credentials"].(*models.DeviceCredentials).DTLS != nil {
		t.Error("dtls block must be omitted when CoAP is disabled")
	}
}

func TestListEventsAndLogsAreScoped(t *testing.T) {
	plat, accID, devID := newTestPlatform(t)
	ctx := context.Background()
	dev, err := plat.GetDevice(devID)
	if err != nil {
		t.Fatal(err)
	}
	if err := plat.RecordEvent(dev, "", "ops", "warning", "TEST_OPS", "hello from test", 0, nil); err != nil {
		t.Fatalf("record event: %v", err)
	}
	if err := plat.StoreLogs(dev, []byte(`{"level":"warn","message":"retry-now"}`)); err != nil {
		t.Fatalf("store logs: %v", err)
	}

	viewer := NewLocal(plat, models.RoleViewer, accID, "main")
	evAny, err := viewer.ListEvents(ctx, devID, "", 10)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	found := false
	for _, e := range evAny.([]models.Event) {
		if e.Code == "TEST_OPS" {
			found = true
		}
	}
	if !found {
		t.Error("device events must include the recorded event")
	}

	logAny, err := viewer.ListLogs(ctx, devID, "", 10)
	if err != nil {
		t.Fatalf("list logs: %v", err)
	}
	logs := logAny.([]models.DeviceLog)
	if len(logs) != 1 || logs[0].Message != "retry-now" {
		t.Fatalf("device logs = %+v", logs)
	}

	// Account-wide listing (devicePK 0) works for the owner...
	allAny, err := viewer.ListEvents(ctx, 0, "", 10)
	if err != nil || len(allAny.([]models.Event)) == 0 {
		t.Fatalf("account-wide events: %v", err)
	}
	// ...and another account sees nothing, and cannot address the device.
	other := NewLocal(plat, models.RoleViewer, accID+1, "other")
	otherAny, err := other.ListEvents(ctx, 0, "", 10)
	if err != nil || len(otherAny.([]models.Event)) != 0 {
		t.Errorf("foreign account must see no events, got %d (err %v)", len(otherAny.([]models.Event)), err)
	}
	if _, err := other.ListEvents(ctx, devID, "", 10); err == nil {
		t.Error("foreign account must not list events of the device")
	}
	if _, err := other.ListLogs(ctx, devID, "", 10); err == nil {
		t.Error("foreign account must not list logs of the device")
	}
}

func TestOTAToolsRespectRolesAndAccount(t *testing.T) {
	plat, accID, devID := newTestPlatform(t)
	plat.SetPublisher(fakeOpsPub{})
	ctx := context.Background()

	fw, err := plat.RegisterFirmware(accID, services.FirmwareInput{
		ProductID: "host", Version: "1.0.0", Size: 4,
		SHA256: "00", URL: "https://example.com/fw.bin",
	})
	if err != nil {
		t.Fatalf("register firmware: %v", err)
	}

	viewer := NewLocal(plat, models.RoleViewer, accID, "main")
	op := NewLocal(plat, models.RoleOperator, accID, "main")

	fwAny, err := viewer.ListFirmware(ctx, "host")
	if err != nil || len(fwAny.([]models.OTAFirmware)) != 1 {
		t.Fatalf("viewer list firmware: %v", err)
	}

	// Viewers may read jobs but never start or cancel them.
	if _, err := viewer.StartOTA(ctx, devID, fw.ID, false); err == nil {
		t.Error("viewer must not start OTA")
	}
	if err := viewer.CancelOTA(ctx, devID, "", ""); err == nil {
		t.Error("viewer must not cancel OTA")
	}

	// Operators start a job for an own device; the device is offline, so it stays pending.
	jobAny, err := op.StartOTA(ctx, devID, fw.ID, false)
	if err != nil {
		t.Fatalf("operator start OTA: %v", err)
	}
	if job := jobAny.(*models.OTAJob); job.FirmwareID != fw.ID {
		t.Errorf("job firmware = %d, want %d", job.FirmwareID, fw.ID)
	}
	jobsAny, err := viewer.ListOTAJobs(ctx, 0)
	if err != nil || len(jobsAny.([]models.OTAJob)) != 1 {
		t.Fatalf("list OTA jobs: %v", err)
	}

	// A foreign account can neither start a job on the device nor use its firmware.
	foreign := NewLocal(plat, models.RoleOperator, accID+1, "other")
	if _, err := foreign.StartOTA(ctx, devID, fw.ID, false); err == nil {
		t.Error("foreign account must not start OTA on the device")
	}
	if _, err := op.StartOTA(ctx, devID, 987654, false); err == nil {
		t.Error("unknown firmware must be rejected")
	}

	if err := op.CancelOTA(ctx, devID, "", "test cancel"); err != nil {
		t.Fatalf("operator cancel OTA: %v", err)
	}
}

func TestOTAFirmwareLifecycleRespectsRolesAndAccount(t *testing.T) {
	plat, accID, devID := newTestPlatform(t)
	plat.SetPublisher(fakeOpsPub{})
	ctx := context.Background()

	viewer := NewLocal(plat, models.RoleViewer, accID, "main")
	op := NewLocal(plat, models.RoleOperator, accID, "main")
	foreignAcc, err := plat.CreateAccount("other", "Other", 0)
	if err != nil {
		t.Fatalf("create foreign account: %v", err)
	}
	foreign := NewLocal(plat, models.RoleOperator, foreignAcc.ID, "other")

	// Viewers never modify the firmware catalog or trigger updates.
	if _, err := viewer.RegisterFirmware(ctx, services.FirmwareInput{ProductID: "host", Version: "1.0.0", URL: "https://example.com/fw.bin"}); err == nil {
		t.Error("viewer must not register firmware")
	}
	if _, err := viewer.UploadFirmware(ctx, services.FirmwareInput{ProductID: "host", Version: "1.0.0"}, []byte("fw")); err == nil {
		t.Error("viewer must not upload firmware")
	}
	if err := viewer.DeleteFirmware(ctx, 1); err == nil {
		t.Error("viewer must not delete firmware")
	}
	if _, err := viewer.NotifyFirmware(ctx, 1, 0, false); err == nil {
		t.Error("viewer must not notify firmware")
	}

	// Register by URL: module defaults to main, validation comes from the service.
	if _, err := op.RegisterFirmware(ctx, services.FirmwareInput{ProductID: "nope", Version: "1.0.0", URL: "https://example.com/fw.bin"}); err == nil {
		t.Error("unknown product must be rejected")
	}
	if _, err := op.RegisterFirmware(ctx, services.FirmwareInput{ProductID: "host", URL: "https://example.com/fw.bin"}); err == nil || !strings.Contains(err.Error(), "version required") {
		t.Errorf("register without version: %v", err)
	}
	if _, err := op.RegisterFirmware(ctx, services.FirmwareInput{ProductID: "host", Version: "1.0.0"}); err == nil || !strings.Contains(err.Error(), "url required") {
		t.Errorf("register without url: %v", err)
	}
	fwAny, err := op.RegisterFirmware(ctx, services.FirmwareInput{
		ProductID: "host", Version: "1.2.0", Size: 10, URL: "https://example.com/fw-1.2.0.bin",
	})
	if err != nil {
		t.Fatalf("register firmware: %v", err)
	}
	fw := fwAny.(*models.OTAFirmware)
	if fw.ID <= 0 || fw.Module != "main" || fw.Version != "1.2.0" || fw.URL != "https://example.com/fw-1.2.0.bin" {
		t.Fatalf("registered firmware = %+v", fw)
	}
	updAny, err := op.RegisterFirmware(ctx, services.FirmwareInput{
		ProductID: "host", Version: "1.2.0", Size: 12, SHA256: "abc", URL: "https://example.com/fw-1.2.0-fixed.bin",
	})
	if err != nil {
		t.Fatalf("re-register firmware: %v", err)
	}
	upd := updAny.(*models.OTAFirmware)
	if upd.ID != fw.ID || upd.URL != "https://example.com/fw-1.2.0-fixed.bin" || upd.Size != 12 || upd.SHA256 != "abc" {
		t.Fatalf("re-registered firmware = %+v, want same id %d with updated fields", upd, fw.ID)
	}

	// Upload stores the file, hashes it and serves it from the platform.
	content := []byte("firmware-image-v2")
	sum := sha256.Sum256(content)
	upAny, err := op.UploadFirmware(ctx, services.FirmwareInput{ProductID: "host", Version: "2.0.0"}, content)
	if err != nil {
		t.Fatalf("upload firmware: %v", err)
	}
	up := upAny.(*models.OTAFirmware)
	if !up.Hosted || up.Size != int64(len(content)) || up.SHA256 != hex.EncodeToString(sum[:]) || up.SignMethod != "sha256" || up.DownloadToken == "" {
		t.Fatalf("uploaded firmware = %+v", up)
	}
	if up.URL != "/ota/fw/"+up.DownloadToken+".bin" {
		t.Errorf("uploaded url = %q", up.URL)
	}
	storedFile := filepath.Join(plat.Cfg.FirmwareDir(), up.DownloadToken+".bin")
	if got, err := os.ReadFile(storedFile); err != nil || !bytes.Equal(got, content) {
		t.Fatalf("stored firmware file: %q, %v", got, err)
	}
	if _, err := op.UploadFirmware(ctx, services.FirmwareInput{ProductID: "host", Version: "2.0.1", SHA256: "deadbeef"}, content); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Errorf("sha256 mismatch upload: %v", err)
	}
	if _, err := op.UploadFirmware(ctx, services.FirmwareInput{ProductID: "host", Version: "2.0.2", Size: 3}, content); err == nil || !strings.Contains(err.Error(), "size mismatch") {
		t.Errorf("size mismatch upload: %v", err)
	}
	if _, err := op.UploadFirmware(ctx, services.FirmwareInput{ProductID: "host", Version: "2.0.3"}, nil); err == nil || !strings.Contains(err.Error(), "empty firmware file") {
		t.Errorf("empty upload: %v", err)
	}

	// Re-uploading the same version replaces the file and removes the old one.
	content2 := []byte("firmware-image-v2-rebuilt")
	up2Any, err := op.UploadFirmware(ctx, services.FirmwareInput{ProductID: "host", Version: "2.0.0"}, content2)
	if err != nil {
		t.Fatalf("re-upload firmware: %v", err)
	}
	up2 := up2Any.(*models.OTAFirmware)
	if up2.ID != up.ID || up2.DownloadToken == up.DownloadToken || up2.Size != int64(len(content2)) {
		t.Fatalf("re-uploaded firmware = %+v, want same id %d with a fresh token", up2, up.ID)
	}
	if _, err := os.Stat(storedFile); !os.IsNotExist(err) {
		t.Errorf("old hosted file must be removed, stat err = %v", err)
	}
	newFile := filepath.Join(plat.Cfg.FirmwareDir(), up2.DownloadToken+".bin")
	if got, err := os.ReadFile(newFile); err != nil || !bytes.Equal(got, content2) {
		t.Fatalf("re-uploaded file: %q, %v", got, err)
	}

	listAny, err := op.ListFirmware(ctx, "host")
	if err != nil {
		t.Fatalf("list firmware: %v", err)
	}
	if list := listAny.([]models.OTAFirmware); len(list) != 2 {
		t.Fatalf("catalog after register + upload = %+v, want 2 entries", list)
	}

	// Another account cannot touch this account's catalog or products...
	if _, err := foreign.RegisterFirmware(ctx, services.FirmwareInput{ProductID: "host", Version: "9.9.9", URL: "https://example.com/x.bin"}); err == nil {
		t.Error("foreign account must not register firmware for another account's product")
	}
	if _, err := foreign.UploadFirmware(ctx, services.FirmwareInput{ProductID: "host", Version: "9.9.9"}, []byte("x")); err == nil {
		t.Error("foreign account must not upload firmware for another account's product")
	}
	if err := foreign.DeleteFirmware(ctx, up.ID); err == nil {
		t.Error("foreign account must not delete another account's firmware")
	}
	if _, err := foreign.NotifyFirmware(ctx, up.ID, 0, false); err == nil {
		t.Error("foreign account must not notify another account's firmware")
	}
	if _, err := foreign.NotifyFirmware(ctx, up.ID, devID, false); err == nil {
		t.Error("foreign account must not notify another account's firmware on this device")
	}
	// ...while its own catalog is separate.
	if _, err := plat.CreateProduct(foreignAcc.ID, services.ProductInput{ProductID: "other", Name: "Other"}); err != nil {
		t.Fatalf("create foreign product: %v", err)
	}
	if _, err := foreign.RegisterFirmware(ctx, services.FirmwareInput{ProductID: "other", Version: "1.0.0", URL: "https://example.com/other.bin"}); err != nil {
		t.Fatalf("foreign register firmware: %v", err)
	}
	ownList, err := op.ListFirmware(ctx, "")
	if err != nil {
		t.Fatalf("list account firmware: %v", err)
	}
	for _, f := range ownList.([]models.OTAFirmware) {
		if f.ProductID == "other" {
			t.Error("own account must not see another account's firmware")
		}
	}

	// Notify: product-wide skips disabled devices and devices already on the version.
	dev2, _, err := plat.CreateDevice(accID, services.DeviceInput{ProductID: "host", DeviceID: "srv2"})
	if err != nil {
		t.Fatalf("create srv2: %v", err)
	}
	dev3, _, err := plat.CreateDevice(accID, services.DeviceInput{ProductID: "host", DeviceID: "srv3"})
	if err != nil {
		t.Fatalf("create srv3: %v", err)
	}
	if err := plat.SetDeviceEnabled(dev3.ID, false); err != nil {
		t.Fatalf("disable srv3: %v", err)
	}
	d1, err := plat.GetDevice(devID)
	if err != nil {
		t.Fatal(err)
	}
	plat.MarkOnline(d1)

	resAny, err := op.NotifyFirmware(ctx, fw.ID, 0, false)
	if err != nil {
		t.Fatalf("notify product: %v", err)
	}
	res := resAny.(*models.OTANotifyResult)
	if res.Started != 2 || res.Skipped != 1 || res.Failed != 0 || len(res.Jobs) != 2 {
		t.Fatalf("product-wide notify = %+v, want 2 started, 1 skipped", res)
	}
	for _, j := range res.Jobs {
		switch j.DevicePK {
		case devID:
			if j.Status != "running" {
				t.Errorf("online device job status = %q, want running", j.Status)
			}
		case dev2.ID:
			if j.Status != "pending" {
				t.Errorf("offline device job status = %q, want pending", j.Status)
			}
		default:
			t.Errorf("unexpected job device %d", j.DevicePK)
		}
	}

	if _, err := plat.DB.Exec(`UPDATE devices SET fw_version='1.2.0' WHERE id=?`, devID); err != nil {
		t.Fatal(err)
	}
	resAny, err = op.NotifyFirmware(ctx, fw.ID, 0, false)
	if err != nil {
		t.Fatalf("notify product again: %v", err)
	}
	if res = resAny.(*models.OTANotifyResult); res.Started != 1 || res.Skipped != 2 || res.Failed != 0 {
		t.Fatalf("notify skips devices on the version = %+v, want 1 started, 2 skipped", res)
	}
	resAny, err = op.NotifyFirmware(ctx, fw.ID, 0, true)
	if err != nil {
		t.Fatalf("force notify product: %v", err)
	}
	if res = resAny.(*models.OTANotifyResult); res.Started != 2 || res.Skipped != 1 || res.Failed != 0 {
		t.Fatalf("force notify = %+v, want 2 started, 1 skipped (disabled)", res)
	}

	// Notify a single device, or a disabled one.
	resAny, err = op.NotifyFirmware(ctx, up.ID, dev2.ID, false)
	if err != nil {
		t.Fatalf("notify device: %v", err)
	}
	if res = resAny.(*models.OTANotifyResult); res.Started != 1 || res.Skipped != 0 || len(res.Jobs) != 1 || res.Jobs[0].DevicePK != dev2.ID {
		t.Fatalf("single-device notify = %+v", res)
	}
	resAny, err = op.NotifyFirmware(ctx, up.ID, dev3.ID, false)
	if err != nil {
		t.Fatalf("notify disabled device: %v", err)
	}
	if res = resAny.(*models.OTANotifyResult); res.Started != 0 || res.Skipped != 1 {
		t.Fatalf("disabled-device notify = %+v, want 1 skipped", res)
	}
	if _, err := op.NotifyFirmware(ctx, up.ID, 987654, false); err == nil {
		t.Error("notify must reject a device outside the account")
	}
	if _, err := op.NotifyFirmware(ctx, 987654, 0, false); err == nil {
		t.Error("notify must reject unknown firmware")
	}

	// Delete removes the hosted file, the catalog row and its jobs.
	if err := op.DeleteFirmware(ctx, up.ID); err != nil {
		t.Fatalf("delete firmware: %v", err)
	}
	if _, err := os.Stat(newFile); !os.IsNotExist(err) {
		t.Errorf("hosted file must be removed on delete, stat err = %v", err)
	}
	listAny, err = op.ListFirmware(ctx, "host")
	if err != nil {
		t.Fatalf("list firmware after delete: %v", err)
	}
	if list := listAny.([]models.OTAFirmware); len(list) != 1 || list[0].ID != fw.ID {
		t.Fatalf("catalog after delete = %+v, want only firmware %d", list, fw.ID)
	}
	jobsAny, err := op.ListOTAJobs(ctx, 0)
	if err != nil {
		t.Fatalf("list OTA jobs: %v", err)
	}
	for _, j := range jobsAny.([]models.OTAJob) {
		if j.FirmwareID == up.ID {
			t.Errorf("job %d for deleted firmware must be removed", j.ID)
		}
	}
	if err := op.DeleteFirmware(ctx, up.ID); err == nil {
		t.Error("deleting a missing firmware must fail")
	}
	if err := op.DeleteFirmware(ctx, 987654); err == nil {
		t.Error("deleting an unknown firmware must fail")
	}

	// Writes are audited as MCP actions against the firmware entity.
	countAudit := func(action string, id int64) int {
		t.Helper()
		var n int
		if err := plat.DB.QueryRow(`SELECT COUNT(1) FROM audit_log WHERE actor_kind='mcp' AND entity_type='firmware' AND action=? AND entity_id=?`,
			action, strconv.FormatInt(id, 10)).Scan(&n); err != nil {
			t.Fatalf("audit count: %v", err)
		}
		return n
	}
	if n := countAudit("create", fw.ID); n != 2 {
		t.Errorf("create audits for firmware %d = %d, want 2 (register + update)", fw.ID, n)
	}
	if n := countAudit("create", up.ID); n != 2 {
		t.Errorf("create audits for firmware %d = %d, want 2 (upload + replace)", up.ID, n)
	}
	if n := countAudit("ota_notify", fw.ID); n != 3 {
		t.Errorf("ota_notify audits for firmware %d = %d, want 3", fw.ID, n)
	}
	if n := countAudit("delete", up.ID); n != 1 {
		t.Errorf("delete audits for firmware %d = %d, want 1", up.ID, n)
	}
}

func TestDecodeFirmwareBase64(t *testing.T) {
	limit := base64.StdEncoding.EncodedLen(services.MaxFirmwareBytes)
	if _, err := decodeFirmwareBase64(strings.Repeat("A", limit+1)); err == nil || !strings.Contains(err.Error(), "firmware larger than 32MB") {
		t.Fatalf("oversize base64: err = %v, want firmware larger than 32MB", err)
	}
	if _, err := decodeFirmwareBase64(" \n\t\r"); err == nil || !strings.Contains(err.Error(), "content_base64 required") {
		t.Fatalf("whitespace base64: err = %v, want content_base64 required", err)
	}
	got, err := decodeFirmwareBase64(" aGVs\nbG8= ")
	if err != nil || string(got) != "hello" {
		t.Fatalf("padded base64 with whitespace = %q, %v", got, err)
	}
	got, err = decodeFirmwareBase64("aGVsbG8")
	if err != nil || string(got) != "hello" {
		t.Fatalf("unpadded base64 = %q, %v", got, err)
	}
}

func connectMCPSession(t *testing.T, ctx context.Context, srv *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("mcp server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "mcpbridge-test", Version: "v1.0.0"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("mcp client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func callToolText(t *testing.T, ctx context.Context, cs *mcp.ClientSession, name string, args map[string]any) (*mcp.CallToolResult, string) {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	text := ""
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	return res, text
}

func TestOTAFirmwareToolsThroughMCPServer(t *testing.T) {
	plat, accID, devID := newTestPlatform(t)
	plat.SetPublisher(fakeOpsPub{})
	ctx := context.Background()
	op := NewLocal(plat, models.RoleOperator, accID, "main")
	op.UserID = 7
	cs := connectMCPSession(t, ctx, NewServer(op))

	tools, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	have := map[string]bool{}
	for _, tl := range tools.Tools {
		have[tl.Name] = true
	}
	for _, name := range []string{"list_firmware", "register_firmware", "upload_firmware", "notify_firmware", "delete_firmware", "start_ota", "list_ota_jobs", "cancel_ota"} {
		if !have[name] {
			t.Errorf("tool %s not registered", name)
		}
	}

	// Handlers validate the fields a schema cannot: blank strings and zero ids.
	res, text := callToolText(t, ctx, cs, "register_firmware", map[string]any{"product_id": " ", "version": "1.0.0", "url": "https://example.com/a.bin"})
	if !res.IsError || !strings.Contains(text, "product_id required") {
		t.Errorf("register with blank product_id: isError=%v text=%q", res.IsError, text)
	}
	res, text = callToolText(t, ctx, cs, "upload_firmware", map[string]any{"product_id": "host", "version": "1.0.0", "content_base64": ""})
	if !res.IsError || !strings.Contains(text, "content_base64 required") {
		t.Errorf("upload without content: isError=%v text=%q", res.IsError, text)
	}
	res, text = callToolText(t, ctx, cs, "upload_firmware", map[string]any{"product_id": "host", "version": " ", "content_base64": "AAAA"})
	if !res.IsError || !strings.Contains(text, "version required") {
		t.Errorf("upload with blank version: isError=%v text=%q", res.IsError, text)
	}
	res, text = callToolText(t, ctx, cs, "upload_firmware", map[string]any{"product_id": "host", "version": "1.0.0", "content_base64": "not*base64!"})
	if !res.IsError || !strings.Contains(text, "not valid base64") {
		t.Errorf("upload invalid base64: isError=%v text=%q", res.IsError, text)
	}
	res, text = callToolText(t, ctx, cs, "notify_firmware", map[string]any{"firmware_id": 0})
	if !res.IsError || !strings.Contains(text, "firmware_id required") {
		t.Errorf("notify without firmware_id: isError=%v text=%q", res.IsError, text)
	}
	res, text = callToolText(t, ctx, cs, "delete_firmware", map[string]any{"id": 0})
	if !res.IsError || !strings.Contains(text, "id required") {
		t.Errorf("delete without id: isError=%v text=%q", res.IsError, text)
	}

	// register_firmware over the wire.
	res, text = callToolText(t, ctx, cs, "register_firmware", map[string]any{
		"product_id": "host", "version": "3.0.0", "url": "https://example.com/fw3.bin", "size": 123,
	})
	if res.IsError {
		t.Fatalf("register_firmware: %s", text)
	}
	var reg models.OTAFirmware
	if err := json.Unmarshal([]byte(text), &reg); err != nil {
		t.Fatalf("register_firmware result: %v (%s)", err, text)
	}
	if reg.ID <= 0 || reg.Module != "main" || reg.URL != "https://example.com/fw3.bin" || reg.Size != 123 {
		t.Fatalf("register_firmware result = %+v", reg)
	}

	// upload_firmware accepts whitespace-wrapped, unpadded base64.
	content := []byte("mcp-uploaded-firmware-v4-content")
	sum := sha256.Sum256(content)
	enc := base64.RawStdEncoding.EncodeToString(content)
	wrapped := enc[:10] + "\n  " + enc[10:] + "\r\n"
	res, text = callToolText(t, ctx, cs, "upload_firmware", map[string]any{
		"product_id": "host", "version": "4.0.0", "content_base64": wrapped, "size": len(content),
	})
	if res.IsError {
		t.Fatalf("upload_firmware: %s", text)
	}
	var up models.OTAFirmware
	if err := json.Unmarshal([]byte(text), &up); err != nil {
		t.Fatalf("upload_firmware result: %v (%s)", err, text)
	}
	if up.ID <= 0 || !up.Hosted || up.Size != int64(len(content)) || up.SHA256 != hex.EncodeToString(sum[:]) || up.DownloadToken == "" {
		t.Fatalf("upload_firmware result = %+v", up)
	}
	storedFile := filepath.Join(plat.Cfg.FirmwareDir(), up.DownloadToken+".bin")
	if got, err := os.ReadFile(storedFile); err != nil || !bytes.Equal(got, content) {
		t.Fatalf("stored firmware file: %q, %v", got, err)
	}

	// notify_firmware product-wide, then for one device resolved by identity.
	res, text = callToolText(t, ctx, cs, "notify_firmware", map[string]any{"firmware_id": reg.ID})
	if res.IsError {
		t.Fatalf("notify_firmware: %s", text)
	}
	var note models.OTANotifyResult
	if err := json.Unmarshal([]byte(text), &note); err != nil {
		t.Fatalf("notify_firmware result: %v (%s)", err, text)
	}
	if note.FirmwareID != reg.ID || note.Started != 1 || note.Skipped != 0 || note.Failed != 0 || len(note.Jobs) != 1 {
		t.Fatalf("notify_firmware result = %+v", note)
	}
	if note.Jobs[0].DevicePK != devID {
		t.Errorf("notified device = %d, want %d", note.Jobs[0].DevicePK, devID)
	}
	_, text = callToolText(t, ctx, cs, "notify_firmware", map[string]any{"firmware_id": reg.ID, "product_id": "host", "device_id": "srv1", "force": true})
	if err := json.Unmarshal([]byte(text), &note); err != nil || note.Started != 1 {
		t.Fatalf("notify_firmware by identity = %+v (err %v, %s)", note, err, text)
	}

	// delete_firmware reports the removed id and drops the hosted file.
	res, text = callToolText(t, ctx, cs, "delete_firmware", map[string]any{"id": up.ID})
	if res.IsError {
		t.Fatalf("delete_firmware: %s", text)
	}
	var del map[string]any
	if err := json.Unmarshal([]byte(text), &del); err != nil || del["deleted"] != true || del["id"] != float64(up.ID) {
		t.Fatalf("delete_firmware result = %q", text)
	}
	if _, err := os.Stat(storedFile); !os.IsNotExist(err) {
		t.Errorf("hosted file must be removed on delete, stat err = %v", err)
	}
	// Deleting a missing firmware is a tool error result, not a transport error.
	res, text = callToolText(t, ctx, cs, "delete_firmware", map[string]any{"id": up.ID})
	if !res.IsError {
		t.Errorf("second delete_firmware must fail, got %q", text)
	}
	// The SDK schema rejects calls that omit required arguments.
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "notify_firmware", Arguments: map[string]any{}})
	if err != nil || res == nil || !res.IsError {
		t.Errorf("notify_firmware without firmware_id: res=%+v err=%v", res, err)
	}

	// A viewer session sees the tools but every firmware write is refused.
	viewer := NewLocal(plat, models.RoleViewer, accID, "main")
	vcs := connectMCPSession(t, ctx, NewServer(viewer))
	writes := []struct {
		name string
		args map[string]any
	}{
		{"register_firmware", map[string]any{"product_id": "host", "version": "5.0.0", "url": "https://example.com/fw5.bin"}},
		{"upload_firmware", map[string]any{"product_id": "host", "version": "5.0.0", "content_base64": base64.StdEncoding.EncodeToString([]byte("fw"))}},
		{"notify_firmware", map[string]any{"firmware_id": reg.ID}},
		{"delete_firmware", map[string]any{"id": reg.ID}},
	}
	for _, w := range writes {
		res, text := callToolText(t, ctx, vcs, w.name, w.args)
		if !res.IsError || !strings.Contains(text, "write access required") {
			t.Errorf("viewer %s: isError=%v text=%q, want write access required", w.name, res.IsError, text)
		}
	}
}
