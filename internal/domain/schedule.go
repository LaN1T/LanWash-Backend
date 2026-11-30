package domain

import "time"

type AvailabilityStatus string

const (
	AvailabilityAvailable   AvailabilityStatus = "AVAILABLE"
	AvailabilityUnavailable AvailabilityStatus = "UNAVAILABLE"
)

type EmployeeAvailability struct {
	EmployeeID  string             `json:"employeeId" db:"employee_id"`
	Day         int64              `json:"day" db:"day"`
	Status      AvailabilityStatus `json:"status" db:"status"`
	StartMinute *int               `json:"startMinute" db:"start_minute"`
	EndMinute   *int               `json:"endMinute" db:"end_minute"`
	Note        string             `json:"note" db:"note"`
	UpdatedAt   int64              `json:"updatedAt" db:"updated_at"`
	UpdatedBy   string             `json:"updatedBy" db:"updated_by"`
}

func ValidAvailabilityStatus(status AvailabilityStatus) bool {
	return status == AvailabilityAvailable || status == AvailabilityUnavailable
}

func ValidateAvailabilityShift(status AvailabilityStatus, startMinute, endMinute *int) error {
	if status == AvailabilityUnavailable {
		if startMinute != nil || endMinute != nil {
			return Invalid("У выходного не должно быть часов смены")
		}
		return nil
	}
	if startMinute == nil && endMinute == nil {
		return nil
	}
	if startMinute == nil || endMinute == nil {
		return Invalid("Укажите начало и конец смены")
	}
	if *startMinute < 0 || *endMinute > 24*60 || *startMinute >= *endMinute {
		return Invalid("Начало смены должно быть раньше конца в пределах одних суток")
	}
	return nil
}

func ValidateScheduleTime(startAt int64, durationMinutes int, now int64) error {
	if durationMinutes < 5 || durationMinutes > 480 {
		return Invalid("Длительность записи должна быть от 5 до 480 минут")
	}
	if startAt%900_000 != 0 {
		return Invalid("Время записи должно быть с шагом 15 минут")
	}
	if startAt <= now {
		return Invalid("Нельзя записаться на прошедшее время")
	}
	dayStart := StartOfDay(startAt)
	if startAt < AtHour(dayStart, 8) || startAt+int64(durationMinutes)*60_000 > AtHour(dayStart, 22) {
		return Invalid("Запись должна проходить с 08:00 до 22:00")
	}
	if startAt >= StartOfDay(now)+BookingHorizonDays*DayMillis {
		return Invalid("Записаться можно не дальше чем на 14 дней вперёд")
	}
	return nil
}

func AvailabilityDay(value string, now int64) (int64, error) {
	parsed, err := time.ParseInLocation("2006-01-02", value, Zone)
	if err != nil {
		return 0, Invalid("Дата должна быть в формате ГГГГ-ММ-ДД")
	}
	day := parsed.UnixMilli()
	if day < StartOfDay(now)-30*DayMillis || day > StartOfDay(now)+90*DayMillis {
		return 0, Invalid("Доступность можно менять от 30 дней назад до 90 дней вперёд")
	}
	return day, nil
}
