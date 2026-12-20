package server

// Tool definitions for tools/list. Descriptions are written for the model that
// reads them: what the tool is for, what it returns, and what to call instead.

type mcpProps = map[string]any

func mcpProp(kind any, description string) map[string]any {
	return map[string]any{"type": kind, "description": description}
}

func mcpTool(name, title, description string, readOnly, destructive bool, required []string, props mcpProps) map[string]any {
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{
		"name":        name,
		"title":       title,
		"description": description,
		"inputSchema": schema,
		"annotations": map[string]any{
			"title":           title,
			"readOnlyHint":    readOnly,
			"destructiveHint": destructive,
			"openWorldHint":   false,
		},
	}
}

// openWorld marks a tool that reaches a system outside Solis.
func openWorld(tool map[string]any) map[string]any {
	tool["annotations"].(map[string]any)["openWorldHint"] = true
	return tool
}

const (
	mcpLocationHelp = `Location as a name ("Garage"), a path ("Office / Desk shelf") or an id.`
	mcpStatusHelp   = "One of: In Use, In Storage, Borrowed, Lost, Disposed."
)

func mcpTools() []map[string]any {
	nullableInt := []string{"integer", "null"}
	locationRef := []string{"string", "integer", "null"}
	tagNames := map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	withDesc := func(schema map[string]any, description string) map[string]any {
		out := map[string]any{"description": description}
		for key, value := range schema {
			out[key] = value
		}
		return out
	}

	itemProps := func(create bool) mcpProps {
		props := mcpProps{
			"name":            mcpProp("string", "What the item is called."),
			"description":     mcpProp("string", "Free-text notes."),
			"quantity":        mcpProp("integer", "How many. Default 1."),
			"status":          map[string]any{"type": "string", "enum": mcpStatuses, "description": mcpStatusHelp + " Default In Storage."},
			"location":        mcpProp(locationRef, mcpLocationHelp+" Default: the Default Room."),
			"location_id":     mcpProp(nullableInt, "Location id; alternative to location."),
			"tags":            withDesc(tagNames, `Tag names, e.g. ["Tools", "Fragile"]. The tags must exist (see list_tags, create_tag).`),
			"tag_ids":         map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Tag ids; alternative to tags."},
			"model_number":    mcpProp("string", "Model number."),
			"serial_number":   mcpProp("string", "Serial number."),
			"purchase_price":  mcpProp([]string{"number", "null"}, "Price paid, as a number."),
			"purchase_date":   mcpProp([]string{"string", "null"}, "YYYY-MM-DD."),
			"birthday":        mcpProp([]string{"string", "null"}, "The item's birthday: the day it came into the owner's hands (delivered or first used), YYYY-MM-DD. Public: shown to guests and printed on its label. Log it whenever it is known; when adding something that is new today, use today's date."),
			"warranty_months": mcpProp(nullableInt, "Warranty length in months."),
			"supplier":        mcpProp("string", "Where it was bought."),
			"custom_fields":   mcpProp([]string{"object", "null"}, `Any extra facts as a flat object, e.g. {"Colour": "black", "Wattage": "65"}.`),
			"public_note":     mcpProp("string", "Shown to a stranger who scans the item's QR label, e.g. \"Reward if returned\". Keep private details out."),
			"image_path":      mcpProp("string", "Path of an already uploaded image. Rarely needed."),
			"receipt_path":    mcpProp("string", "Path of an already uploaded receipt. Rarely needed."),
		}
		if !create {
			props["id"] = mcpProp("integer", "Id of the item to change.")
			props["tags"] = withDesc(tagNames, "Replaces all tags with these tag names. To change only some, use add_tags / remove_tags.")
			props["tag_ids"] = map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Replaces all tags with these tag ids."}
			props["add_tags"] = withDesc(tagNames, "Tag names to add, keeping the others.")
			props["remove_tags"] = withDesc(tagNames, "Tag names to take off, keeping the others.")
			props["location"] = mcpProp(locationRef, mcpLocationHelp+" Moves the item.")
			props["status"] = map[string]any{"type": "string", "enum": mcpStatuses, "description": mcpStatusHelp}
			props["quantity"] = mcpProp("integer", "How many.")
		}
		return props
	}
	lifecycle := func(what string) mcpProps {
		return mcpProps{
			"id": mcpProp("integer", "Id of the "+what+"."),
			"action": map[string]any{
				"type": "string", "enum": []string{"remove", "archive", "restore", "permanent"},
				"description": `"remove" (default): soft delete, hidden but restorable. "archive": keep but mark as no longer current. "restore": back to active. "permanent": erase for good, cannot be undone.`,
			},
		}
	}

	return []map[string]any{
		mcpTool("overview", "Inventory overview",
			"Start here. Returns the item counts by status, every location as a path with its item count, every tag with its item count, and the valid statuses. Takes no arguments.",
			true, false, nil, mcpProps{}),

		mcpTool("list_items", "Find items",
			`Search the inventory. All filters are optional and combine with AND. Returns {total, returned, next_offset?, items} where each item is a short summary (id, name, quantity, status, location path, tag names). Use get_item for everything about one item. Examples: {"query": "usb cable"}, {"location": "Garage"}, {"status": "Borrowed"}, {"tag": "Tools", "location": "Office"}.`,
			true, false, nil, mcpProps{
				"query":                mcpProp("string", "Words to look for; every word must appear somewhere in the item's name, description, model, serial, supplier, custom fields, location path or tags. Case does not matter."),
				"location":             mcpProp([]string{"string", "integer"}, mcpLocationHelp+" Includes its sub-locations."),
				"location_id":          mcpProp("integer", "Location id; alternative to location."),
				"include_sublocations": mcpProp("boolean", "Default true. Set false to list only what is directly in the location."),
				"status":               map[string]any{"type": "string", "enum": mcpStatuses, "description": mcpStatusHelp},
				"tag":                  mcpProp([]string{"string", "integer"}, "Tag name or id."),
				"show_removed":         mcpProp("boolean", "Also include soft-removed items. Default false."),
				"detail":               mcpProp("boolean", "Return full records instead of summaries. Default false; prefer get_item."),
				"limit":                mcpProp("integer", "Maximum items to return. Default 50, at most 500."),
				"offset":               mcpProp("integer", "Skip this many matches; pass the previous next_offset to page."),
			}),

		mcpTool("get_item", "Get one item",
			`Everything about one item: description, model and serial, purchase details, custom fields, tags, location path and its QR/short URL. Give exactly one of id, slug or name. A name that matches several items returns an error listing them with ids.`,
			true, false, nil, mcpProps{
				"id":   mcpProp("integer", "Item id."),
				"slug": mcpProp("string", "The short code on the item's label, or its short URL."),
				"name": mcpProp("string", "Item name; exact or partial, case does not matter."),
			}),

		mcpTool("create_item", "Add an item",
			`Add an item to the inventory and return the full record, including its short URL for a QR label. Only name is required. Example: {"name": "Torque wrench", "location": "Garage", "tags": ["Tools"], "status": "In Storage"}.`,
			false, false, []string{"name"}, itemProps(true)),

		mcpTool("update_item", "Change an item",
			`Change one item by id and return the full record. Only the fields you send change; send null to clear location, purchase_price, purchase_date, birthday, warranty_months or custom_fields. Example: {"id": 12, "status": "Borrowed", "add_tags": ["Lent out"]}.`,
			false, false, []string{"id"}, itemProps(false)),

		mcpTool("move_items", "Move items",
			`Move one or more items to a location in one call. Example: {"ids": [3, 4, 9], "location": "Office / Desk shelf"}. Returns the ids that moved and any that were not found.`,
			false, false, []string{"ids", "location"}, mcpProps{
				"ids":         map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Ids of the items to move."},
				"location":    mcpProp([]string{"string", "integer"}, mcpLocationHelp),
				"location_id": mcpProp("integer", "Location id; alternative to location."),
			}),

		mcpTool("delete_item", "Remove, archive or restore an item",
			`Change an item's lifecycle. The default action "remove" is a soft delete that "restore" undoes. Use "permanent" only when the user has clearly asked to erase the item for good.`,
			false, true, []string{"id"}, lifecycle("item")),

		mcpTool("list_locations", "List locations",
			"All locations, sorted by path, each with id, name, path, description and the number of items directly in it.",
			true, false, nil, mcpProps{
				"query":        mcpProp("string", "Only locations whose path or description contains this text."),
				"show_removed": mcpProp("boolean", "Also include soft-removed locations. Default false."),
			}),

		mcpTool("create_location", "Add a location",
			`Add a place where items are kept. Give parent to nest it, e.g. {"name": "Top drawer", "parent": "Office / Desk"}.`,
			false, false, []string{"name"}, mcpProps{
				"name":        mcpProp("string", "Name of the place."),
				"description": mcpProp("string", "Free-text notes."),
				"parent":      mcpProp(locationRef, "The location this one is inside: name, path or id. Omit for a top-level location."),
				"parent_id":   mcpProp(nullableInt, "Parent location id; alternative to parent."),
				"image_path":  mcpProp("string", "Path of an already uploaded image. Rarely needed."),
			}),

		mcpTool("update_location", "Change a location",
			"Rename, re-describe or re-parent one location by id. Only the fields you send change; parent null makes it top-level. Items inside move with it.",
			false, false, []string{"id"}, mcpProps{
				"id":          mcpProp("integer", "Id of the location to change."),
				"name":        mcpProp("string", "New name."),
				"description": mcpProp("string", "New notes."),
				"parent":      mcpProp(locationRef, "New parent: name, path or id; null for top-level."),
				"parent_id":   mcpProp(nullableInt, "New parent id; alternative to parent."),
				"image_path":  mcpProp("string", "Path of an already uploaded image. Rarely needed."),
			}),

		mcpTool("delete_location", "Remove, archive or restore a location",
			`Change a location's lifecycle. The default action "remove" is a soft delete that "restore" undoes. Use "permanent" only when the user has clearly asked for it.`,
			false, true, []string{"id"}, lifecycle("location")),

		mcpTool("list_tags", "List tags",
			"All tags with id, name, colour and description.",
			true, false, nil, mcpProps{
				"show_removed": mcpProp("boolean", "Also include soft-removed tags. Default false."),
			}),

		mcpTool("create_tag", "Add a tag",
			`Add a tag that items can carry, e.g. {"name": "Fragile", "color": "#C3361F"}.`,
			false, false, []string{"name"}, mcpProps{
				"name":        mcpProp("string", "Tag name; must not exist yet."),
				"color":       mcpProp("string", "Hex colour such as #3b82f6. Optional."),
				"description": mcpProp("string", "What the tag means."),
			}),

		mcpTool("update_tag", "Change a tag",
			"Rename, recolour or re-describe one tag by id. Only the fields you send change.",
			false, false, []string{"id"}, mcpProps{
				"id":          mcpProp("integer", "Id of the tag to change."),
				"name":        mcpProp("string", "New name."),
				"color":       mcpProp("string", "Hex colour such as #3b82f6."),
				"description": mcpProp("string", "What the tag means."),
			}),

		mcpTool("delete_tag", "Remove, archive or restore a tag",
			`Change a tag's lifecycle. The default action "remove" is a soft delete that "restore" undoes. Use "permanent" only when the user has clearly asked for it.`,
			false, true, []string{"id"}, lifecycle("tag")),

		openWorld(mcpTool("list_label_printers", "List label printers",
			"The label printers Solis can print item labels on, asked live: whether each printer is online, the paper in it, the label styles on offer, the fields a label carries and the limits of one print. Takes no arguments. Errors if label printing is not set up.",
			true, false, nil, mcpProps{})),

		// Not read-only: the first label for an item may create its short link.
		openWorld(mcpTool("preview_item_label", "Preview an item's label",
			`Show the label that print_item_label would print, without printing: returns what would be sent (name, QR link, note, the item's birthday if it has one), any warnings from the label service (e.g. text cut to fit) and each page as an image. Give one item by id, slug or name, or several with ids. Example: {"name": "torque wrench"}.`,
			false, false, nil, labelProps())),

		openWorld(mcpTool("print_item_label", "Print an item's label",
			`Print a label for one item (id, slug or name) or several (ids) on the label printer. Uses paper: call it when the user asked for a print. Returns what was sent, warnings, and each print job with its status after a wait of a few seconds, plus a summary. Statuses: "done" printed; "queued"/"printing" still going, it finishes on its own; "failed" did not print; "unconfirmed" very likely printed, the printer just did not confirm: do not print again, ask the user to look at the paper. Never repeat a print because of a timeout or an unclear answer. Example: {"id": 12, "copies": 2}.`,
			false, false, nil, labelProps())),
	}
}

func labelProps() mcpProps {
	return mcpProps{
		"id":      mcpProp("integer", "Item id."),
		"slug":    mcpProp("string", "The short code on the item's label, or its short URL."),
		"name":    mcpProp("string", "Item name; exact or partial, case does not matter."),
		"ids":     map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Ids of several items, one label each, in this order. Use instead of id, slug and name."},
		"note":    mcpProp("string", `The label's short note line. Default: taken from the item (usually its public note). "" prints no note. With ids, every label gets this note.`),
		"style":   mcpProp("string", "A label style from list_label_printers, by id or name. Default: the printer's default style."),
		"copies":  mcpProp("integer", "How many times to print the whole run. Default 1."),
		"printer": mcpProp("string", "Which label printer, by id or name from list_label_printers. Default: the default printer."),
	}
}
