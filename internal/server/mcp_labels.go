package server

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"Solis/internal/db"
	"Solis/internal/labelprint"
)

// MCP tools for label printing. They build the same labelOrder as the web
// dialog (labels.go); what differs is the answer, which is written for an
// agent: what was sent, what the service warned about, and how the print
// ended after a short wait.

const (
	// How long print_item_label watches its jobs before answering "still
	// printing", and how often it looks. A page takes a few seconds on the B21.
	mcpPrintWait = 8 * time.Second
	mcpPrintPoll = 700 * time.Millisecond
	// Page images returned by preview_item_label; a longer run is described
	// in text only.
	mcpMaxPreviewImages = 6
)

// mcpLabelTools are the tools that wait on another system and so need more
// than the server's usual write timeout.
var mcpLabelTools = map[string]bool{"list_label_printers": true, "preview_item_label": true, "print_item_label": true}

// mcpRich is a tool result with images next to its JSON text.
type mcpRich struct {
	Value any
	PNGs  []string // base64
}

func (s *Server) mcpListLabelPrinters(uid int64, args map[string]any) (any, error) {
	if len(s.labels) == 0 {
		return nil, errLabelsOff
	}
	ctx, cancel := context.WithTimeout(context.Background(), labelCallTimeout)
	defer cancel()

	printers := make([]map[string]any, 0, len(s.labels))
	for _, target := range s.labels {
		printer := map[string]any{"id": target.ID, "name": target.Name, "default": target.Default, "note_from": target.NoteFrom}
		target.client.Forget() // an agent asking wants the state now, not a minute ago
		described, err := target.client.Describe(ctx)
		if err != nil {
			printer["available"] = false
			printer["problem"] = newLabelFailure(err).Message
		} else {
			printer["available"] = true
			printer["online"] = described.Printer.Online
			printer["model"] = described.Printer.Model
			printer["paper"] = described.Printer.Paper
			printer["styles"] = described.Styles
			printer["fields"] = described.Fields
			printer["max_labels"] = described.Limits.MaxEntries
			printer["max_copies"] = described.Limits.MaxCopies
		}
		printers = append(printers, printer)
	}
	return map[string]any{"printers": printers}, nil
}

// mcpLabelOrder resolves the arguments shared by preview_item_label and
// print_item_label.
func (s *Server) mcpLabelOrder(ctx context.Context, uid int64, args map[string]any) (*labelOrder, error) {
	target, err := s.labelTargetFor(stringArg(args, "printer", ""))
	if err != nil {
		return nil, err
	}

	var items []labelItem
	var note *string
	if _, given := args["note"]; given {
		text := stringArg(args, "note", "")
		note = &text
	}
	if raw, several := args["ids"]; several {
		ids, err := int64SliceArg(raw)
		if err != nil || len(ids) == 0 {
			return nil, fmt.Errorf("ids must be a non-empty array of item ids")
		}
		for _, id := range ids {
			item, err := s.db.GetItem(uid, id)
			if err != nil {
				return nil, fmt.Errorf("item id %d not found; nothing was sent. Use list_items to search", id)
			}
			items = append(items, labelItem{Item: item, Note: note})
		}
	} else {
		item, err := s.findItem(uid, args)
		if err != nil {
			return nil, err
		}
		items = append(items, labelItem{Item: item, Note: note})
	}

	copies, _ := int64Arg(args, "copies")
	order, err := s.newLabelOrder(ctx, target, items, stringArg(args, "style", ""), int(copies))
	if err != nil {
		return nil, newLabelFailure(err)
	}
	return order, nil
}

// mcpLabelResult is the part of the answer preview and print share.
func mcpLabelResult(order *labelOrder, rendering *labelprint.Rendering) map[string]any {
	pages := make([]map[string]any, len(rendering.Pages))
	for i, page := range rendering.Pages {
		pages[i] = map[string]any{"page": i, "size_mm": page.Mm, "size_px": page.Px, "labels": page.Entries, "style": page.Style}
	}
	result := map[string]any{
		"printer": map[string]string{"id": order.Target.ID, "name": order.Target.Name},
		"copies":  order.Request.Copies,
		"labels":  order.Sent,
		"pages":   pages,
	}
	if len(rendering.Warnings) > 0 {
		result["warnings"] = rendering.Warnings
	}
	var notes []string
	for _, sent := range order.Sent {
		if sent.LongLink {
			notes = append(notes, fmt.Sprintf("The QR code for %q carries Solis's long built-in link because the short-link service could not be reached; the code is denser than usual.", sent.Name))
		}
	}
	if len(notes) > 0 {
		result["notes"] = notes
	}
	return result
}

func (s *Server) mcpPreviewItemLabel(uid int64, args map[string]any) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), labelCallTimeout)
	defer cancel()
	order, err := s.mcpLabelOrder(ctx, uid, args)
	if err != nil {
		return nil, err
	}
	rendering, err := order.Target.client.Preview(ctx, order.Request)
	if err != nil {
		return nil, newLabelFailure(err)
	}

	result := mcpLabelResult(order, rendering)
	result["printed"] = false
	rich := &mcpRich{Value: result}
	for i, page := range rendering.Pages {
		if i == mcpMaxPreviewImages {
			result["images_omitted"] = len(rendering.Pages) - mcpMaxPreviewImages
			break
		}
		rich.PNGs = append(rich.PNGs, page.PNG)
	}
	return rich, nil
}

func (s *Server) mcpPrintItemLabel(uid int64, args map[string]any) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), labelCallTimeout)
	defer cancel()
	order, err := s.mcpLabelOrder(ctx, uid, args)
	if err != nil {
		return nil, err
	}
	rendering, err := order.Target.client.Print(ctx, order.Request)
	if err != nil {
		failure := newLabelFailure(err)
		if failure.Kind == "unreachable" || failure.Kind == "bad_answer" {
			// The request may have arrived all the same. Do not let an
			// agent conclude that trying again is harmless.
			return nil, fmt.Errorf("%s It is not certain that nothing printed: ask the user to look at the printer before printing again", failure.Message)
		}
		return nil, failure
	}

	printedAt := s.recordLabelPrint(uid, order, rendering)
	jobs := s.watchLabelJobs(ctx, order.Target, rendering.Jobs)
	failed := false
	for _, job := range jobs {
		s.labelJobSeen(uid, order.Target.ID, job)
		failed = failed || job.Status == labelprint.JobFailed
	}
	result := mcpLabelResult(order, rendering)
	if printedAt != "" && !failed {
		// What get_item now reports as label_printed_at for these items. After
		// a failed page its items kept their old value, so nothing is claimed.
		result["label_printed_at"] = db.LabelPrintedTime(sql.NullString{String: printedAt, Valid: true}).Format(time.RFC3339)
	}
	result["jobs"] = jobs
	result["summary"] = labelJobSummary(jobs)
	return result, nil
}

// watchLabelJobs follows jobs until all have ended or mcpPrintWait is over,
// and returns them as last seen. It only looks; nothing is ever sent again.
func (s *Server) watchLabelJobs(ctx context.Context, target *labelTarget, jobs []labelprint.Job) []labelprint.Job {
	wait, poll := s.labelJobWait, s.labelJobPoll
	if wait == 0 {
		wait = mcpPrintWait
	}
	if poll == 0 {
		poll = mcpPrintPoll
	}
	jobs = append([]labelprint.Job(nil), jobs...)
	deadline := time.Now().Add(wait)
	for {
		pending := false
		for i := range jobs {
			if jobs[i].Finished() {
				continue
			}
			if seen, err := target.client.Job(ctx, jobs[i].ID); err == nil {
				seen.Page = jobs[i].Page
				jobs[i] = *seen
			}
			pending = pending || !jobs[i].Finished()
		}
		if !pending || time.Now().Add(poll).After(deadline) {
			return jobs
		}
		select {
		case <-ctx.Done():
			return jobs
		case <-time.After(poll):
		}
	}
}

// labelJobSummary says in one line how a print ended, with the instruction
// that matters most to an agent first.
func labelJobSummary(jobs []labelprint.Job) string {
	var done, unconfirmed, running int
	var failures []string
	for _, job := range jobs {
		switch job.Status {
		case labelprint.JobDone:
			done++
		case labelprint.JobUnconfirmed:
			unconfirmed++
		case labelprint.JobFailed:
			failures = append(failures, fmt.Sprintf("page %d: %s", job.Page+1, job.Error))
		default:
			running++
		}
	}
	var parts []string
	if unconfirmed > 0 {
		parts = append(parts, fmt.Sprintf("UNCONFIRMED: %d page(s) were sent completely but the printer did not confirm the end. They have very likely printed. Do NOT print again; ask the user to look at the paper first.", unconfirmed))
	}
	if len(failures) > 0 {
		parts = append(parts, fmt.Sprintf("FAILED: %s. Nothing is retried automatically; tell the user before trying again.", strings.Join(failures, "; ")))
	}
	if running > 0 {
		parts = append(parts, fmt.Sprintf("Still printing: %d page(s) had not finished when this answer was written. They continue on their own; do not send them again.", running))
	}
	if done > 0 {
		parts = append(parts, fmt.Sprintf("Printed: %d page(s).", done))
	}
	if len(parts) == 0 {
		return "The label service accepted the request but reported no print job."
	}
	return strings.Join(parts, " ")
}
