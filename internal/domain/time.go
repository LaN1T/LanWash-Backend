package domain

import (
	"time"
	_ "time/tzdata" // часовой пояс мойки не зависит от образа контейнера
)

// Zone — часовой пояс моек (WashTime.zone в Android-приложении).
var Zone = func() *time.Location {
	loc, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		panic(err)
	}
	return loc
}()

const DayMillis int64 = 86_400_000

func At(ms int64) time.Time { return time.UnixMilli(ms).In(Zone) }

// DateKey — календарная дата в часовом поясе мойки в виде ГГГГММДД.
func DateKey(ms int64) int {
	t := At(ms)
	return t.Year()*10000 + int(t.Month())*100 + t.Day()
}

// StartOfDay — начало дня (00:00 по Москве), в который попадает момент ms.
func StartOfDay(ms int64) int64 {
	t := At(ms)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, Zone).UnixMilli()
}

// AtHour — момент hour:00 в день, которому принадлежит ms.
func AtHour(dayMs int64, hour int) int64 {
	t := At(dayMs)
	return time.Date(t.Year(), t.Month(), t.Day(), hour, 0, 0, 0, Zone).UnixMilli()
}
