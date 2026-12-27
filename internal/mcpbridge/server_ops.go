package mcpbridge

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"cogitor-iot-platform/internal/services"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultListLimit = 50
	maxListLimit     = 500
)

// MaxRequestBodyBytes is the HTTP body limit for the /mcp endpoint: a 32MB
// firmware image base64-encoded plus JSON overhead.
const MaxRequestBodyBytes = (services.MaxFirmwareBytes+2)/3*4 + (1 << 20)

func clampLimit(n int) int {
	switch {
	case n <= 0:
		return defaultListLimit
	case n > maxListLimit:
		return maxListLimit
	}
	return n
}

// optionalDeviceID resolves a device when one is given and returns 0 (all
// devices in the account) when no device identifier was supplied.
func optionalDeviceID(ctx context.Context, b Backend, id int64, productID, deviceID string) (int64, error) {
	if id == 0 && productID == "" && deviceID == "" {
		return 0, nil
	}
	return resolveDeviceID(ctx, b, id, productID, deviceID)
}

// registerOpsTools exposes CoAP status, device events and device logs.
func registerOpsTools(s *mcp.Server, backend Backend) {
	type emptyIn struct{}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_coap_status",
		Description: "CoAP status for this account: listener state (UDP and DTLS addresses), active CoAP devices (remote address, Observe observers, queued downlinks, last seen) and recent CoAP events. Devices connected over CoAP also show coap_session in get_device.connection.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyIn) (*mcp.CallToolResult, any, error) {
		out, err := backend.CoAPStatus(ctx)
		if err != nil {
			return errResult(err), nil, nil
		}
		return textOK(out)
	})

	type listEventsIn struct {
		ID        int64  `json:"id,omitempty" jsonschema:"device primary key (optional)"`
		ProductID string `json:"product_id,omitempty" jsonschema:"product_id, used with device_id (optional)"`
		DeviceID  string `json:"device_id,omitempty" jsonschema:"device_id, used with product_id (optional)"`
		Severity  string `json:"severity,omitempty" jsonschema:"filter: info|warning|error|critical (optional)"`
		Limit     int    `json:"limit,omitempty" jsonschema:"max rows, default 50, max 500"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_events",
		Description: "List device events, newest first: connects (with transport mqtt/coap/coaps), disconnects, OTA, rules-bus messages in and out. Omit the device to list events across the account.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listEventsIn) (*mcp.CallToolResult, any, error) {
		devicePK, err := optionalDeviceID(ctx, backend, in.ID, in.ProductID, in.DeviceID)
		if err != nil {
			return errResult(err), nil, nil
		}
		out, err := backend.ListEvents(ctx, devicePK, in.Severity, clampLimit(in.Limit))
		if err != nil {
			return errResult(err), nil, nil
		}
		return textOK(out)
	})

	type listLogsIn struct {
		ID        int64  `json:"id,omitempty" jsonschema:"device primary key (optional)"`
		ProductID string `json:"product_id,omitempty" jsonschema:"product_id, used with device_id (optional)"`
		DeviceID  string `json:"device_id,omitempty" jsonschema:"device_id, used with product_id (optional)"`
		Level     string `json:"level,omitempty" jsonschema:"minimum level: trace|debug|info|warn|crit (optional)"`
		Limit     int    `json:"limit,omitempty" jsonschema:"max rows, default 50, max 500"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_logs",
		Description: "List device debug logs (sent by devices with logsEnabled desired attribute), newest first. Omit the device to list logs across the account.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listLogsIn) (*mcp.CallToolResult, any, error) {
		devicePK, err := optionalDeviceID(ctx, backend, in.ID, in.ProductID, in.DeviceID)
		if err != nil {
			return errResult(err), nil, nil
		}
		out, err := backend.ListLogs(ctx, devicePK, in.Level, clampLimit(in.Limit))
		if err != nil {
			return errResult(err), nil, nil
		}
		return textOK(out)
	})
}

// registerOTATools exposes firmware catalog and OTA job control.
func registerOTATools(s *mcp.Server, backend Backend) {
	type listFirmwareIn struct {
		ProductID string `json:"product_id,omitempty" jsonschema:"filter by product_id (optional)"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_firmware",
		Description: "List registered firmware images (id, product_id, version, size, checksum). Use the id as firmware_id in start_ota, notify_firmware or delete_firmware.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listFirmwareIn) (*mcp.CallToolResult, any, error) {
		out, err := backend.ListFirmware(ctx, in.ProductID)
		if err != nil {
			return errResult(err), nil, nil
		}
		return textOK(out)
	})

	type registerFirmwareIn struct {
		ProductID  string `json:"product_id" jsonschema:"product_id of the product this firmware targets"`
		Module     string `json:"module,omitempty" jsonschema:"module name (optional, default main)"`
		Version    string `json:"version" jsonschema:"firmware version string"`
		URL        string `json:"url" jsonschema:"download URL of the firmware image"`
		Size       int64  `json:"size,omitempty" jsonschema:"image size in bytes (optional)"`
		SHA256     string `json:"sha256,omitempty" jsonschema:"SHA-256 checksum of the image (optional)"`
		SignMethod string `json:"sign_method,omitempty" jsonschema:"signature scheme (optional)"`
		Sign       string `json:"sign,omitempty" jsonschema:"signature value (optional)"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "register_firmware",
		Description: "Register a firmware image for a product by download URL. Registering the same product, module and version again updates the entry. Requires write access.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in registerFirmwareIn) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.ProductID) == "" {
			return errResult(fmt.Errorf("product_id required")), nil, nil
		}
		out, err := backend.RegisterFirmware(ctx, services.FirmwareInput{
			ProductID: in.ProductID, Module: in.Module, Version: in.Version, Size: in.Size,
			SHA256: in.SHA256, SignMethod: in.SignMethod, Sign: in.Sign, URL: in.URL,
		})
		if err != nil {
			return errResult(err), nil, nil
		}
		return textOK(out)
	})

	type uploadFirmwareIn struct {
		ProductID     string `json:"product_id" jsonschema:"product_id of the product this firmware targets"`
		Module        string `json:"module,omitempty" jsonschema:"module name (optional, default main)"`
		Version       string `json:"version" jsonschema:"firmware version string"`
		ContentBase64 string `json:"content_base64" jsonschema:"firmware image bytes, base64-encoded (whitespace is ignored)"`
		Size          int64  `json:"size,omitempty" jsonschema:"expected image size in bytes (optional)"`
		SHA256        string `json:"sha256,omitempty" jsonschema:"expected SHA-256 hex digest of the image (optional)"`
		SignMethod    string `json:"sign_method,omitempty" jsonschema:"signature scheme (optional, default sha256)"`
		Sign          string `json:"sign,omitempty" jsonschema:"signature value (optional)"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "upload_firmware",
		Description: "Upload a firmware image to platform storage and register it for a product. Pass the file bytes base64-encoded in content_base64 (max 32MB decoded); the platform stores the file, computes its SHA-256 and serves it to devices itself. Requires write access.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in uploadFirmwareIn) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(in.ProductID) == "" {
			return errResult(fmt.Errorf("product_id required")), nil, nil
		}
		if strings.TrimSpace(in.Version) == "" {
			return errResult(fmt.Errorf("version required")), nil, nil
		}
		data, err := decodeFirmwareBase64(in.ContentBase64)
		if err != nil {
			return errResult(err), nil, nil
		}
		out, err := backend.UploadFirmware(ctx, services.FirmwareInput{
			ProductID: in.ProductID, Module: in.Module, Version: in.Version, Size: in.Size,
			SHA256: in.SHA256, SignMethod: in.SignMethod, Sign: in.Sign,
		}, data)
		if err != nil {
			return errResult(err), nil, nil
		}
		return textOK(out)
	})

	type notifyFirmwareIn struct {
		FirmwareID int64  `json:"firmware_id" jsonschema:"firmware id from list_firmware"`
		ID         int64  `json:"id,omitempty" jsonschema:"device primary key (optional; omit for every enabled device of the firmware's product)"`
		ProductID  string `json:"product_id,omitempty" jsonschema:"product_id when resolving the target device by identity (optional)"`
		DeviceID   string `json:"device_id,omitempty" jsonschema:"device_id when resolving the target device by identity (optional)"`
		Force      bool   `json:"force,omitempty" jsonschema:"also notify devices already running this version"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "notify_firmware",
		Description: "Start OTA jobs for a firmware image on every enabled device of its product, or on one device when a device is given. Disabled devices and devices already on this version are skipped unless force is true. Returns started, skipped and failed counts. Requires write access.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in notifyFirmwareIn) (*mcp.CallToolResult, any, error) {
		if in.FirmwareID <= 0 {
			return errResult(fmt.Errorf("firmware_id required")), nil, nil
		}
		devicePK, err := optionalDeviceID(ctx, backend, in.ID, in.ProductID, in.DeviceID)
		if err != nil {
			return errResult(err), nil, nil
		}
		out, err := backend.NotifyFirmware(ctx, in.FirmwareID, devicePK, in.Force)
		if err != nil {
			return errResult(err), nil, nil
		}
		return textOK(out)
	})

	type deleteFirmwareIn struct {
		ID int64 `json:"id" jsonschema:"firmware id from list_firmware"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "delete_firmware",
		Description: "Delete a firmware image and its OTA jobs. Requires write access.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in deleteFirmwareIn) (*mcp.CallToolResult, any, error) {
		if in.ID <= 0 {
			return errResult(fmt.Errorf("id required")), nil, nil
		}
		if err := backend.DeleteFirmware(ctx, in.ID); err != nil {
			return errResult(err), nil, nil
		}
		return textOK(map[string]any{"deleted": true, "id": in.ID})
	})

	type startOTAIn struct {
		ID         int64  `json:"id,omitempty" jsonschema:"device primary key"`
		ProductID  string `json:"product_id,omitempty" jsonschema:"product_id when resolving by identity"`
		DeviceID   string `json:"device_id,omitempty" jsonschema:"device_id when resolving by identity"`
		FirmwareID int64  `json:"firmware_id" jsonschema:"firmware id from list_firmware"`
		Force      bool   `json:"force,omitempty" jsonschema:"start even if the device already runs this version"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "start_ota",
		Description: "Start an OTA update job for a device with a registered firmware image. The device is updated when it is online; otherwise the job waits as pending. Requires write access.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in startOTAIn) (*mcp.CallToolResult, any, error) {
		if in.FirmwareID <= 0 {
			return errResult(fmt.Errorf("firmware_id required")), nil, nil
		}
		id, err := resolveDeviceID(ctx, backend, in.ID, in.ProductID, in.DeviceID)
		if err != nil {
			return errResult(err), nil, nil
		}
		out, err := backend.StartOTA(ctx, id, in.FirmwareID, in.Force)
		if err != nil {
			return errResult(err), nil, nil
		}
		return textOK(out)
	})

	type listOTAIn struct {
		ID        int64  `json:"id,omitempty" jsonschema:"device primary key (optional)"`
		ProductID string `json:"product_id,omitempty" jsonschema:"product_id, used with device_id (optional)"`
		DeviceID  string `json:"device_id,omitempty" jsonschema:"device_id, used with product_id (optional)"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_ota_jobs",
		Description: "List OTA jobs with status and progress, newest first. Omit the device to list jobs across the account.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listOTAIn) (*mcp.CallToolResult, any, error) {
		devicePK, err := optionalDeviceID(ctx, backend, in.ID, in.ProductID, in.DeviceID)
		if err != nil {
			return errResult(err), nil, nil
		}
		out, err := backend.ListOTAJobs(ctx, devicePK)
		if err != nil {
			return errResult(err), nil, nil
		}
		return textOK(out)
	})

	type cancelOTAIn struct {
		ID        int64  `json:"id,omitempty" jsonschema:"device primary key"`
		ProductID string `json:"product_id,omitempty" jsonschema:"product_id when resolving by identity"`
		DeviceID  string `json:"device_id,omitempty" jsonschema:"device_id when resolving by identity"`
		Module    string `json:"module,omitempty" jsonschema:"OTA module to cancel (optional, default main)"`
		Reason    string `json:"reason,omitempty" jsonschema:"reason recorded on the job"`
	}
	mcp.AddTool(s, &mcp.Tool{
		Name:        "cancel_ota",
		Description: "Cancel the active OTA job of a device. Requires write access.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in cancelOTAIn) (*mcp.CallToolResult, any, error) {
		id, err := resolveDeviceID(ctx, backend, in.ID, in.ProductID, in.DeviceID)
		if err != nil {
			return errResult(err), nil, nil
		}
		if err := backend.CancelOTA(ctx, id, in.Module, in.Reason); err != nil {
			return errResult(err), nil, nil
		}
		return textOK(map[string]any{"cancelled": true, "device_pk": id})
	})
}

// decodeFirmwareBase64 decodes firmware content from base64, tolerating
// whitespace and missing padding, and rejects images over MaxFirmwareBytes
// before allocating the decoded buffer.
func decodeFirmwareBase64(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n':
			return -1
		}
		return r
	}, s)
	if s == "" {
		return nil, fmt.Errorf("content_base64 required")
	}
	if len(s) > base64.StdEncoding.EncodedLen(services.MaxFirmwareBytes) {
		return nil, fmt.Errorf("firmware larger than 32MB")
	}
	data, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		data, err = base64.RawStdEncoding.DecodeString(s)
	}
	if err != nil {
		return nil, fmt.Errorf("content_base64 is not valid base64")
	}
	if len(data) > services.MaxFirmwareBytes {
		return nil, fmt.Errorf("firmware larger than 32MB")
	}
	return data, nil
}
