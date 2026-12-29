package server

import (
	"fmt"
	"strings"
	"testing"
)

func TestInlineGroupValidation(t *testing.T) {
	server := newTestServer(t)
	c := server.claimed()
	seedReviewedDraft(t, server, "group-check")
	item := c.createItem(map[string]any{"name": "Before"})
	valid := strings.Repeat("é", 78) + " x"
	padded := "  " + strings.Repeat("é", 78) + "   x "
	long := valid + "y"
	names := []string{padded}
	for i := 1; i < 50; i++ {
		names = append(names, fmt.Sprintf("Kit %d", i))
	}
	names = append(names, "  kit   1 ", " ", valid)
	check := func(t *testing.T, r response, key string) {
		t.Helper()
		var problem struct{ Fields map[string]string }
		r.json(t, &problem)
		if r.Status != 400 || len(problem.Fields) != 1 || problem.Fields[key] == "" {
			t.Errorf("expected only %s, got %d %v", key, r.Status, problem.Fields)
		}
	}
	check(t, c.do("POST", "/api/v1/groups/rooms", map[string]string{"name": long}), "name")
	for _, flow := range []string{"add", "review", "edit", "preset"} {
		t.Run(flow, func(t *testing.T) {
			submit := func(input map[string]any) response {
				switch flow {
				case "review":
					return c.do("POST", "/api/v1/imports/group-check/save", map[string]any{"candidate": -1, "item": input})
				case "edit":
					return c.put(fmt.Sprintf("/api/v1/items/%d", item.ID), item.Revision, input)
				case "preset":
					return c.do("POST", "/api/v1/presets", input)
				default:
					return c.do("POST", "/api/v1/items", input)
				}
			}
			input := map[string]any{"name": "Lamp " + flow, "notes": "Preserve me", "room": padded, "category": padded, "tags": names, "collections": names}
			for _, key := range []string{"room", "category", "tags", "collections"} {
				original := input[key]
				if key == "tags" || key == "collections" {
					input[key] = append(names, "Kit 50")
					check(t, submit(input), key)
					input[key] = []string{long}
				} else {
					input[key] = long
				}
				check(t, submit(input), key)
				input[key] = original
			}
			result := submit(input)
			if result.Status != 200 && result.Status != 201 {
				t.Fatalf("corrected: %d %s", result.Status, result.Body)
			}
			if flow == "preset" {
				var preset struct {
					Room, Category    string
					Tags, Collections []string
				}
				result.json(t, &preset)
				if preset.Room != valid || preset.Category != valid || len(preset.Tags) != 50 || len(preset.Collections) != 50 {
					t.Fatal("preset not normalized")
				}
				result = c.do("POST", "/api/v1/items", map[string]any{"name": input["name"], "notes": input["notes"], "room": preset.Room, "category": preset.Category, "tags": preset.Tags, "collections": preset.Collections})
			}
			var saved struct {
				Name, Notes       string
				Room, Category    struct{ Name string }
				Tags, Collections []struct{ Name string }
			}
			result.json(t, &saved)
			if saved.Name != input["name"] || saved.Notes != input["notes"] || saved.Room.Name != valid || saved.Category.Name != valid || len(saved.Tags) != 50 || len(saved.Collections) != 50 {
				t.Errorf("corrected fields did not persist: %s", result.Body)
			}
		})
	}
}
