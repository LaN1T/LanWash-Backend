package httpapi_test

import (
	"net/http"
	"testing"

	"github.com/mixelka75/lanwash-backend/internal/app"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

func TestSchedulePastVisitBecomesNoShowButFutureStaysExpected(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	past := e.book(w, 12, []string{w.baseService}, 0)
	future := e.book(w, 15, []string{w.baseService}, 0)
	e.clock.Add(2*60*60_000 + 20*60_000)

	var schedule app.ScheduleResponse
	e.must(http.MethodGet, "/v1/washes/"+w.washID+"/schedule?from=2026-11-02&to=2026-11-15", w.owner, nil, &schedule)
	statuses := map[string]domain.AppointmentStatus{}
	for _, appointment := range schedule.Appointments {
		statuses[appointment.ID] = appointment.Status
	}
	if statuses[past.ID] != domain.StatusCancelled {
		t.Fatalf("past visit must be cancelled as a no-show: %+v", statuses)
	}
	if statuses[future.ID] != domain.StatusExpected {
		t.Fatalf("future visit must stay expected: %+v", statuses)
	}
}

func TestScheduleRolesAvailabilityAndOverlaps(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	ownerSnapshot := e.snapshot(w.owner)
	employeeID := ownerSnapshot.Employees[0].ID
	clientSnapshot := e.snapshot(w.client)
	clientID := *clientSnapshot.CurrentUserID
	startAt := domain.AtHour(start, 13) + 15*60_000

	var first domain.Appointment
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/appointments", w.owner, map[string]any{
		"clientId": clientID, "carId": w.carID, "serviceIds": []string{w.baseService}, "startAt": startAt, "post": 1,
	}, &first)
	if first.StartAt != startAt || first.Post != 1 {
		t.Fatalf("managed booking: %+v", first)
	}

	var reg app.LoginResult
	e.must(http.MethodPost, "/v1/auth/register", "", map[string]string{"app": "client", "name": "Второй Клиент",
		"phone": "+79000000005", "password": "Client2026pass"}, &reg)
	secondToken := reg.Token
	secondSnapshot := e.snapshot(secondToken)
	secondClientID := *secondSnapshot.CurrentUserID
	var secondCar domain.Car
	e.must(http.MethodPost, "/v1/cars", secondToken, map[string]string{"brand": "Ford", "model": "Focus", "plate": "b234ce", "region": "77"}, &secondCar)

	var second domain.Appointment
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/appointments", w.admin, map[string]any{
		"clientId": secondClientID, "carId": secondCar.ID, "serviceIds": []string{w.baseService}, "startAt": startAt, "post": 2,
	}, &second)
	if second.Post != 2 {
		t.Fatalf("admin booking: %+v", second)
	}

	if code := e.call(http.MethodPost, "/v1/washes/"+w.washID+"/appointments", w.employee, map[string]any{
		"clientId": secondClientID, "carId": secondCar.ID, "serviceIds": []string{w.baseService}, "startAt": startAt, "post": 2,
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("duplicate client/post booking: HTTP %d", code)
	}
	if code := e.call(http.MethodGet, "/v1/washes/"+w.washID+"/schedule?from=2026-11-02&to=2026-11-15", w.client, nil, nil); code != http.StatusForbidden {
		t.Fatalf("client must not read business schedule: HTTP %d", code)
	}

	for _, token := range []string{w.owner, w.employee, w.admin} {
		var schedule app.ScheduleResponse
		e.must(http.MethodGet, "/v1/washes/"+w.washID+"/schedule?from=2026-11-02&to=2026-11-15", token, nil, &schedule)
		if len(schedule.Appointments) != 2 || len(schedule.Users) != 2 || len(schedule.Cars) != 2 || len(schedule.Employees) != 1 {
			t.Fatalf("schedule: %+v", schedule)
		}
	}

	e.must(http.MethodPut, "/v1/employees/"+employeeID+"/availability", w.employee, map[string]any{
		"day": "2026-11-03", "status": "UNAVAILABLE", "note": "Выходной",
	}, nil)
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/employees", w.owner, map[string]string{
		"name": "Другой Кассир", "position": "Кассир", "phone": "+79000000006", "temporaryPassword": "Kassa2026pass",
	}, nil)
	otherEmployeeToken := e.login("business", "+79000000006", "Kassa2026pass")
	if code := e.call(http.MethodPut, "/v1/employees/"+employeeID+"/availability", otherEmployeeToken, map[string]any{
		"day": "2026-11-03", "status": "AVAILABLE",
	}, nil); code != http.StatusForbidden {
		t.Fatalf("employee changed someone else's availability: HTTP %d", code)
	}
	e.must(http.MethodPut, "/v1/employees/"+employeeID+"/availability", w.admin, map[string]any{
		"day": "2026-11-04", "status": "AVAILABLE", "note": "Короткая смена", "startMinute": 540, "endMinute": 1080,
	}, nil)
	if code := e.call(http.MethodPut, "/v1/employees/"+employeeID+"/availability", w.owner, map[string]any{
		"day": "2026-11-04", "status": "AVAILABLE", "startMinute": 1080, "endMinute": 540,
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("reverse shift accepted: HTTP %d", code)
	}

	var schedule app.ScheduleResponse
	e.must(http.MethodGet, "/v1/washes/"+w.washID+"/schedule?from=2026-11-02&to=2026-11-15", w.owner, nil, &schedule)
	if len(schedule.Availability) != 2 || len(schedule.Employees) != 2 {
		t.Fatalf("availability: %+v employees: %+v", schedule.Availability, schedule.Employees)
	}
	var shortShift *domain.EmployeeAvailability
	for index := range schedule.Availability {
		if schedule.Availability[index].Note == "Короткая смена" {
			shortShift = &schedule.Availability[index]
		}
	}
	if shortShift == nil || shortShift.StartMinute == nil || *shortShift.StartMinute != 540 || shortShift.EndMinute == nil || *shortShift.EndMinute != 1080 {
		t.Fatalf("shift hours were not saved: %+v", shortShift)
	}
	e.must(http.MethodDelete, "/v1/employees/"+employeeID+"/availability/2026-11-04", w.owner, nil, nil)

	movedAt := domain.AtHour(start, 14) + 30*60_000
	e.must(http.MethodPatch, "/v1/appointments/"+first.ID+"/time", w.employee, map[string]any{"startAt": movedAt, "post": 1}, &first)
	if first.StartAt != movedAt {
		t.Fatalf("reschedule: %+v", first)
	}
	if code := e.call(http.MethodPatch, "/v1/appointments/"+second.ID+"/time", w.admin, map[string]any{"startAt": movedAt, "post": 1}, nil); code != http.StatusBadRequest {
		t.Fatalf("overlap after reschedule: HTTP %d", code)
	}

	e.must(http.MethodPost, "/v1/appointments/"+second.ID+"/cancel", w.admin, nil, nil)
	var quarter domain.Appointment
	e.must(http.MethodPost, "/v1/appointments", secondToken, map[string]any{
		"washId": w.washID, "carId": secondCar.ID, "serviceIds": []string{w.baseService},
		"startAt": domain.AtHour(start, 13) + 45*60_000, "bonusSpend": 0,
	}, &quarter)
	if quarter.Post != 2 {
		t.Fatalf("13:45–14:45 overlaps the moved visit on the first post, so the second must be assigned: %+v", quarter)
	}
}

func TestManagedClientCreationAndAutomaticPost(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	phone := "+79000000099"
	input := map[string]any{"name": "Новый Клиент", "phone": phone, "brand": "Kia", "model": "Rio", "plate": "A000AA", "region": "77"}
	var created app.ManagedClientResponse
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/clients", w.employee, input, &created)
	if created.User.Name != "Новый Клиент" || created.User.Role != domain.RoleClient || !created.User.Guest || len(created.Cars) != 1 || !created.Cars[0].IsDefault {
		t.Fatalf("managed client: %+v", created)
	}
	var found app.ScheduleClientResponse
	e.must(http.MethodGet, "/v1/washes/"+w.washID+"/clients?phone=%2B79000000099", w.owner, nil, &found)
	if found.User != nil {
		t.Fatalf("guest must not be offered as a registered account: %+v", found)
	}
	var repeated app.ManagedClientResponse
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/clients", w.employee, input, &repeated)
	if repeated.User.ID != created.User.ID {
		t.Fatalf("repeat must reuse guest: %+v", repeated)
	}
	var registration app.LoginResult
	e.must(http.MethodPost, "/v1/auth/register", "", map[string]string{"app": "client", "name": "Новый Клиент", "phone": phone, "password": "Client2026pass"}, &registration)
	clientToken := registration.Token
	if clientToken == "" {
		t.Fatal("guest cannot self-register")
	}
	startAt := domain.AtHour(start, 13) + 15*60_000
	var first domain.Appointment
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/appointments", w.employee, map[string]any{
		"clientId": created.User.ID, "carId": created.Cars[0].ID, "serviceIds": []string{w.baseService}, "startAt": startAt, "post": 0,
	}, &first)
	if first.Post != 1 {
		t.Fatalf("first automatic post: %+v", first)
	}
	var second domain.Appointment
	e.must(http.MethodPost, "/v1/washes/"+w.washID+"/appointments", w.owner, map[string]any{
		"clientId": *e.snapshot(w.client).CurrentUserID, "carId": w.carID, "serviceIds": []string{w.baseService}, "startAt": startAt, "post": 0,
	}, &second)
	if second.Post != 2 {
		t.Fatalf("second automatic post: %+v", second)
	}
	if code := e.call(http.MethodPost, "/v1/washes/"+w.washID+"/clients", clientToken, input, nil); code != http.StatusForbidden {
		t.Fatalf("client created a managed client: HTTP %d", code)
	}
	invalid := map[string]any{"name": "Новый Клиент", "phone": "+79000000098", "brand": "Kia", "model": "Rio", "plate": "bad", "region": "77"}
	if code := e.call(http.MethodPost, "/v1/washes/"+w.washID+"/clients", w.owner, invalid, nil); code != http.StatusBadRequest {
		t.Fatalf("invalid car accepted: HTTP %d", code)
	}
}
