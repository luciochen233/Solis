package server

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"Solis/internal/db"
	"Solis/internal/labelprint"
)

// callBlocks runs a tool and returns every content block of its result.
func callBlocks(t *testing.T, srv *Server, tool string, args map[string]any) []map[string]any {
	t.Helper()
	code, decoded := rpc(t, srv, "tools/call", map[string]any{"name": tool, "arguments": args})
	result, ok := decoded["result"].(map[string]any)
	if code != http.StatusOK || !ok || result["isError"] != false {
		t.Fatalf("%s: HTTP %d, %v", tool, code, decoded)
	}
	var blocks []map[string]any
	for _, block := range result["content"].([]any) {
		blocks = append(blocks, block.(map[string]any))
	}
	return blocks
}

func TestMCPLabelToolsAreDescribedTruthfully(t *testing.T) {
	srv := newMCPTestServer(t)
	_, decoded := rpc(t, srv, "tools/list", nil)
	annotations := map[string]map[string]any{}
	for _, raw := range decoded["result"].(map[string]any)["tools"].([]any) {
		tool := raw.(map[string]any)
		annotations[tool["name"].(string)] = tool["annotations"].(map[string]any)
	}
	for name, readOnly := range map[string]bool{"list_label_printers": true, "preview_item_label": false, "print_item_label": false} {
		got, ok := annotations[name]
		if !ok {
			t.Fatalf("%s is not listed", name)
		}
		// All three talk to the label service; none of them deletes anything.
		if got["readOnlyHint"] != readOnly || got["openWorldHint"] != true || got["destructiveHint"] != false {
			t.Errorf("%s annotations: %v", name, got)
		}
	}
	if annotations["get_item"]["openWorldHint"] != false {
		t.Error("get_item stays inside Solis")
	}

	_, decoded = rpc(t, srv, "initialize", map[string]any{})
	if instructions := decoded["result"].(map[string]any)["instructions"].(string); !strings.Contains(instructions, "print_item_label") || !strings.Contains(instructions, "unconfirmed") {
		t.Errorf("instructions do not cover label printing: %s", instructions)
	}
}

// Without [[labels.targets]] the tools exist and say what is missing.
func TestMCPLabelToolsWithoutATarget(t *testing.T) {
	srv := newMCPTestServer(t)
	seedMCP(t, srv)
	for tool, args := range map[string]map[string]any{
		"list_label_printers": {},
		"preview_item_label":  {"name": "Torque wrench"},
		"print_item_label":    {"name": "Torque wrench"},
	} {
		mustFail(t, srv, tool, args, "not set up")
	}
}

func TestMCPListLabelPrinters(t *testing.T) {
	srv, service := labelTestServer(t, nil)
	printer := mustCall(t, srv, "list_label_printers", nil)["printers"].([]any)[0].(map[string]any)
	if printer["id"] != "home" || printer["name"] != "B21 at home" || printer["online"] != true || printer["model"] != "B21" {
		t.Fatalf("printer: %v", printer)
	}
	if len(printer["fields"].([]any)) != 3 || len(printer["styles"].([]any)) != 1 || printer["max_copies"] != float64(10) {
		t.Errorf("printer details: %v", printer)
	}
	if _, has := printer["key"]; has {
		t.Error("the key must never be listed")
	}

	// Asked again, it reports the state now, not the remembered one.
	service.SetOnline(false)
	printer = mustCall(t, srv, "list_label_printers", nil)["printers"].([]any)[0].(map[string]any)
	if printer["online"] != false {
		t.Errorf("printer should be offline now: %v", printer)
	}

	// A service that cannot be reached is listed with the reason.
	srv.labels[0].client, _ = labelprint.New("http://127.0.0.1:1", "solis", labelTestKey)
	printer = mustCall(t, srv, "list_label_printers", nil)["printers"].([]any)[0].(map[string]any)
	if printer["available"] != false || !strings.Contains(printer["problem"].(string), "cannot be reached") {
		t.Errorf("unreachable printer: %v", printer)
	}
}

func TestMCPPreviewItemLabel(t *testing.T) {
	srv, service := labelTestServer(t, nil)
	wrench := addLabelItem(t, srv, db.Item{Name: "Torque wrench", PublicNote: "Garage"})
	level := addLabelItem(t, srv, db.Item{Name: "Spirit level"})

	blocks := callBlocks(t, srv, "preview_item_label", map[string]any{"name": "torque"})
	if len(blocks) != 2 || blocks[0]["type"] != "text" || blocks[1]["type"] != "image" || blocks[1]["mimeType"] != "image/png" {
		t.Fatalf("content blocks: %v", blocks)
	}
	if raw, err := base64.StdEncoding.DecodeString(blocks[1]["data"].(string)); err != nil || !strings.HasPrefix(string(raw), "\x89PNG") {
		t.Errorf("the image block is not a PNG (%v)", err)
	}

	result := mustCall(t, srv, "preview_item_label", map[string]any{"id": wrench.ID})
	label := result["labels"].([]any)[0].(map[string]any)
	if result["printed"] != false || label["name"] != "Torque wrench" || label["note"] != "Garage" || label["qr"] == "" {
		t.Errorf("preview: %v", result)
	}
	for _, call := range service.Calls() {
		if call.Op == "print" {
			t.Fatal("a preview printed")
		}
	}

	// Several items, with one note for all and the service's warning passed on.
	result = mustCall(t, srv, "preview_item_label", map[string]any{"ids": []any{wrench.ID, level.ID, wrench.ID}, "note": strings.Repeat("x", 70)})
	if len(result["labels"].([]any)) != 3 || len(result["pages"].([]any)) != 2 || len(result["warnings"].([]any)) != 3 {
		t.Errorf("batch preview: %v", result)
	}
	if entries := lastEntries(t, service); entries[1]["name"] != "Spirit level" {
		t.Errorf("order of entries: %v", entries)
	}

	mustFail(t, srv, "preview_item_label", map[string]any{"ids": []any{wrench.ID, 9999}}, "9999", "nothing was sent")
	mustFail(t, srv, "preview_item_label", map[string]any{"name": "wrench", "style": "fancy"}, "Standard")
	mustFail(t, srv, "preview_item_label", map[string]any{"name": "wrench", "printer": "office"}, "home")
	mustFail(t, srv, "preview_item_label", map[string]any{"name": "wrench", "font_size": 12}, "unknown argument")
	mustFail(t, srv, "preview_item_label", map[string]any{}, "id, slug or name")
}

func TestMCPPrintItemLabel(t *testing.T) {
	srv, service := labelTestServer(t, nil)
	wrench := addLabelItem(t, srv, db.Item{Name: "Torque wrench", PublicNote: "Garage"})

	result := mustCall(t, srv, "print_item_label", map[string]any{"id": wrench.ID, "copies": 2, "note": ""})
	job := result["jobs"].([]any)[0].(map[string]any)
	if job["status"] != labelprint.JobDone || !strings.HasPrefix(result["summary"].(string), "Printed: 1 page") || result["copies"] != float64(2) {
		t.Errorf("print: %v", result)
	}
	if entries := lastEntries(t, service); len(entries) != 1 || entries[0]["note"] != "" {
		t.Errorf(`note "" should print no note: %v`, entries)
	}

	// Unconfirmed is reported as such, with the instruction not to retry.
	service.SetFinalStatus(labelprint.JobUnconfirmed)
	result = mustCall(t, srv, "print_item_label", map[string]any{"name": "wrench"})
	if summary := result["summary"].(string); !strings.HasPrefix(summary, "UNCONFIRMED") || !strings.Contains(summary, "Do NOT print again") {
		t.Errorf("unconfirmed summary: %s", summary)
	}

	service.SetFinalStatus(labelprint.JobFailed)
	result = mustCall(t, srv, "print_item_label", map[string]any{"name": "wrench"})
	if summary := result["summary"].(string); !strings.HasPrefix(summary, "FAILED: page 1: the printer stopped answering") {
		t.Errorf("failed summary: %s", summary)
	}

	// A print that outlasts the wait is "still printing", not an error, and
	// the tool looked without sending anything a second time.
	service.SetFinalStatus(labelprint.JobDone)
	srv.labelJobWait, srv.labelJobPoll = time.Millisecond, 50*time.Millisecond
	before := len(service.Calls())
	result = mustCall(t, srv, "print_item_label", map[string]any{"name": "wrench"})
	if summary := result["summary"].(string); !strings.HasPrefix(summary, "Still printing") || !strings.Contains(summary, "do not send them again") {
		t.Errorf("slow print summary: %s", summary)
	}
	prints := 0
	for _, call := range service.Calls()[before:] {
		if call.Op == "print" {
			prints++
		}
	}
	if prints != 1 {
		t.Errorf("%d print requests for one tool call", prints)
	}

	service.SetOnline(false)
	mustFail(t, srv, "print_item_label", map[string]any{"name": "wrench"}, "off or asleep", "nothing was printed")

	// When the service cannot be reached the agent must not assume a retry is harmless.
	srv.labels[0].client.Forget()
	srv.labels[0].client, _ = labelprint.New("http://127.0.0.1:1", "solis", labelTestKey)
	mustFail(t, srv, "print_item_label", map[string]any{"name": "wrench"}, "cannot be reached")
}

// An item's birthday is stored, validated, reported with its label, and sent
// to the label service only when the service has a field for it.
func TestMCPBirthdayOnItemsAndLabels(t *testing.T) {
	srv, service := labelTestServer(t, nil)

	created := mustCall(t, srv, "create_item", map[string]any{"name": "Field recorder", "birthday": "2026-12-19"})
	if created["birthday"] != "2026-12-19" {
		t.Fatalf("create_item: %v", created)
	}
	id := created["id"]
	mustFail(t, srv, "update_item", map[string]any{"id": id, "birthday": "19/12/2026"}, "YYYY-MM-DD")
	if got := mustCall(t, srv, "get_item", map[string]any{"id": id}); got["birthday"] != "2026-12-19" {
		t.Errorf("a refused update changed the birthday: %v", got)
	}
	listed := mustCall(t, srv, "list_items", map[string]any{"query": "recorder"})
	if summary := listed["items"].([]any)[0].(map[string]any); summary["birthday"] != "2026-12-19" {
		t.Errorf("list_items summary: %v", summary)
	}

	// The stock service has no birthday field: reported, not sent.
	result := mustCall(t, srv, "preview_item_label", map[string]any{"id": id})
	if label := result["labels"].([]any)[0].(map[string]any); label["birthday"] != "2026-12-19" {
		t.Errorf("preview does not report the birthday: %v", label)
	}
	if entries := lastEntries(t, service); entries[0]["birthday"] != "" {
		t.Errorf("birthday sent to a service that did not ask for it: %v", entries[0])
	}

	service.SetFields([]labelprint.Field{
		{Name: "name", Label: "Name", Kind: "text", Required: true, MaxChars: 40},
		{Name: "qr", Label: "QR", Kind: "qr"},
		{Name: "birthday", Label: "Birthday", Kind: "text", MaxChars: 10},
	})
	srv.labels[0].client.Forget()
	mustCall(t, srv, "preview_item_label", map[string]any{"id": id})
	if entries := lastEntries(t, service); entries[0]["birthday"] != "2026-12-19" {
		t.Errorf("birthday not sent to a service that asks for it: %v", entries[0])
	}

	cleared := mustCall(t, srv, "update_item", map[string]any{"id": id, "birthday": nil})
	if _, has := cleared["birthday"]; has {
		t.Errorf("null did not clear the birthday: %v", cleared)
	}
}
