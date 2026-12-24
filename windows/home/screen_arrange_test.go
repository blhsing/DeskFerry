//go:build windows

package homewindows

import (
	"reflect"
	"strings"
	"testing"

	"deskferry/internal/screenview"
)

func TestMatchTargets(t *testing.T) {
	locals := []screenview.Display{{ID: "L1", Width: 1920, Height: 1080}, {ID: "L2", Width: 2560, Height: 1440}}
	remotes := []screenview.Display{{ID: "R1", Width: 2880, Height: 1800}, {ID: "R2", Width: 3840, Height: 2160}}
	for _, test := range []struct {
		name        string
		remotes     []screenview.Display
		assignments []fullscreenAssignment
		want        []screenview.DisplayTarget
	}{
		{"one each", remotes, []fullscreenAssignment{{Local: "L1", Remote: "R1"}, {Local: "L2", Remote: "r2"}}, []screenview.DisplayTarget{{Display: "R1", Width: 1920, Height: 1080}, {Display: "R2", Width: 2560, Height: 1440}}},
		{"nothing and all are left out", remotes, []fullscreenAssignment{{Local: "L1", Remote: "all"}, {Local: "L2"}}, nil},
		{"the first monitor showing it decides", remotes, []fullscreenAssignment{{Local: "L1", Remote: "R1"}, {Local: "L2", Remote: "R1"}}, []screenview.DisplayTarget{{Display: "R1", Width: 1920, Height: 1080}}},
		{"all of one monitor is that monitor", remotes[:1], []fullscreenAssignment{{Local: "L1"}, {Local: "L2", Remote: "all"}}, []screenview.DisplayTarget{{Display: "R1", Width: 2560, Height: 1440}}},
	} {
		if got := matchTargets(locals, test.remotes, test.assignments); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %+v, want %+v", test.name, got, test.want)
		}
	}
}

func TestArrangeTexts(t *testing.T) {
	displays := []screenview.Display{{ID: "R1", Name: "Display 1"}}
	wanted := []screenview.DisplayTarget{{Display: "R1", Width: 2560, Height: 1440}}
	for match, want := range map[string]string{
		screenview.MatchExact:     "matches this PC's",
		screenview.MatchSameShape: "Display 1 does not offer 2560×1440 and uses 1920×1080.",
		screenview.MatchNone:      "Display 1 offers no resolution like 2560×1440 and stays at 1920×1080.",
		screenview.MatchFailed:    "Display 1 could not change to 2560×1440: refused.",
	} {
		if got := matchText(wanted, []screenview.DisplayMatch{{Display: "R1", Width: 1920, Height: 1080, Match: match, Error: "refused"}}, displays); !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", match, got, want)
		}
	}
	if got := matchText(nil, nil, displays); got != "" {
		t.Errorf("restoring says %q", got)
	}
	for want, result := range map[string]screenview.GatherResult{
		"Every window is already on Display 1.":                {},
		"Moved 1 window to Display 1.":                         {Moved: 1},
		"Moved 4 windows to Display 1; 1 window did not move.": {Moved: 4, Failed: 1},
		"Could not move 2 windows to Display 1.":               {Failed: 2},
	} {
		if got := gatherText(result, "Display 1"); got != want {
			t.Errorf("%+v: %q, want %q", result, got, want)
		}
	}
}
