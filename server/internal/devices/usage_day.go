package devices

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// One day's token usage by machine and by model (docs/server/machines.md "One day by machine and model", hub feature
// usage_day): the Overview's look at yesterday in one request. The same rows as the calendar (usage_history.go), so
// the day's total is its day there; the parts come from the rows by directory with their detail (usage_projects.go's
// dirSpans), which name the machine and the model of every row in one read.

// usageDayDate is the day ?date= names (2006-01-02) at its midnight in loc, or yesterday's without it. Only the
// calendar's days are taken (GET /api/v1/usage/days' most, today included): ok is false for any other.
func usageDayDate(v string, now time.Time, loc *time.Location) (day time.Time, ok bool) {
	y, m, d := now.In(loc).Date()
	if v == "" {
		return time.Date(y, m, d-1, 0, 0, 0, 0, loc), true
	}
	day, err := time.ParseInLocation(time.DateOnly, v, loc)
	if err != nil || day.After(time.Date(y, m, d, 0, 0, 0, 0, loc)) || day.Before(time.Date(y, m, d-usageDaysMax+1, 0, 0, 0, 0, loc)) {
		return time.Time{}, false
	}
	return day, true
}

// usageDay sums the day from day's midnight in loc to the next one: every machine's tokens, and each machine's and
// each model's part of them, largest first.
func (d *Devices) usageDay(ctx context.Context, day time.Time, loc *time.Location) (devicewire.UsageDay, error) {
	y, m, dd := day.In(loc).Date()
	bounds := []time.Time{time.Date(y, m, dd, 0, 0, 0, 0, loc), time.Date(y, m, dd+1, 0, 0, 0, 0, loc)}
	spans, stored, err := d.dirSpans(ctx, bounds, true, nil)
	if err != nil {
		return devicewire.UsageDay{}, err
	}
	out := devicewire.UsageDay{Date: bounds[0].Format(time.DateOnly), Zone: loc.String(), Stored: stored}
	machines, models := partSums{}, partSums{}
	for _, s := range spans {
		if s.Span != 0 {
			continue
		}
		t := dirSpanTokens(s)
		addTokens(&out.Total, t)
		machines.add(s.Machine, t)
		models.add(s.Model, t)
	}
	out.Machines = machines.sorted(func(id string) string {
		if m := d.machineByID(id); m != nil {
			return m.cfg.Name
		}
		return ""
	})
	out.Models = models.sorted(nil)
	return out, nil
}

// usageDayRoutes is GET /api/v1/usage/day[?date=2006-01-02]: yesterday in the user's zone without a date.
func (d *Devices) usageDayRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/usage/day", func(w http.ResponseWriter, r *http.Request) {
		loc := d.location()
		day, ok := usageDayDate(r.URL.Query().Get("date"), time.Now(), loc)
		if !ok {
			writeErr(w, http.StatusBadRequest, i18n.Err("http-status.bad_request"))
			return
		}
		out, err := d.usageDay(r.Context(), day, loc)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, devicewire.UsageDayReply{Usage: out})
	})
}
