package support

import (
	"regexp"
	"time"
)

const MaxBytes = 16 << 10
const Path = "/matchroute/v1/reports"

type Report struct {
	Version                                   string
	Active                                    bool
	Checked                                   bool
	SetupOK                                   bool
	Nodes, DirectMS, VPNMS, LossPct, JitterMS int
	Events                                    []Event
}
type Event struct {
	When                                   time.Time `json:"-"`
	AgeSec                                 int
	Stage, Route                           string
	ErrorCode                              int
	Out, In                                int64
	Stalls, GapMS, QueueMS, WriteMS, Drops int
	RTT, Peak, Jitter, LostIn, LostOut     int
	Pending, LoadMS, Errors                int
	HasAssets, HasJitter, HasLoss          bool
}

var release = regexp.MustCompile(`^(dev|v?[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}(-rc[0-9]{1,3})?)$`)

func (r Report) Valid() bool {
	if !release.MatchString(r.Version) || len(r.Events) > 16 || len(r.Events) == 0 && !r.Checked || r.LossPct < 0 || r.LossPct > 100 {
		return false
	}
	for _, n := range []int{r.Nodes, r.DirectMS, r.VPNMS, r.JitterMS} {
		if n < 0 || n > 100000 {
			return false
		}
	}
	for _, e := range r.Events {
		switch e.Stage {
		case "Ошибка подключения", "Подключение включено", "Поиск матча", "Сессия найдена", "Переход в игру", "Вход подтверждён", "Ошибка входа", "Нет ответов", "Игра до запуска", "Возврат в лобби", "Ошибка загрузки при входе", "Итоги этапа", "Задержка загрузки", "Загрузка восстановилась":
		default:
			return false
		}
		switch e.Route {
		case "напрямую", "WARP", "через ВПН", "неизвестно":
		default:
			return false
		}
		if e.AgeSec < 0 || e.AgeSec > 1800 || e.ErrorCode < 0 || e.ErrorCode > 99 || e.Out < 0 || e.In < 0 {
			return false
		}
		for _, n := range []int{e.Stalls, e.GapMS, e.QueueMS, e.WriteMS, e.Drops, e.RTT, e.Peak, e.Jitter, e.LostIn, e.LostOut, e.Pending, e.LoadMS, e.Errors} {
			if n < 0 || n > 100000000 {
				return false
			}
		}
	}
	return true
}
