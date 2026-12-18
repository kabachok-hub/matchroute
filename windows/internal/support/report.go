package support

import (
	"regexp"
	"time"
)

const MaxBytes = 16 << 10
const Path = "/matchroute/v1/reports"

type Probe struct {
	Sent, Received, MedianMS, JitterMS int
}
type Selection struct {
	Direct, Warp, Masque Probe
	Relay                string
	Fallback             bool
}
type Report struct {
	CurrentRegion                             *RegionInfo `json:",omitempty"`
	RelayOut                                  int64       `json:",omitempty"`
	RelayIn                                   int64       `json:",omitempty"`
	Selection                                 *Selection  `json:",omitempty"`
	LogState                                  string      `json:",omitempty"`
	NetworkChanged                            bool        `json:",omitempty"`
	Version                                   string
	Active                                    bool
	Checked                                   bool
	SetupOK                                   bool
	Nodes, DirectMS, VPNMS, LossPct, JitterMS int
	Events                                    []Event
}

var FortniteStages = map[string]string{
	"Matchmaking Begin":                              "начало подбора",
	"Refresh MCP Profiles":                           "обновление профиля",
	"Validity Checks":                                "проверка условий входа",
	"QosUpdate":                                      "проверка качества связи",
	"Anticheat":                                      "проверка античита",
	"Install Game Features":                          "установка компонентов игры",
	"Request Reservation":                            "запрос места",
	"Wait For World Session":                         "ожидание игровой сессии",
	"Find World Session":                             "поиск игровой сессии",
	"Request World Token":                            "запрос доступа к сессии",
	"Call Matchmaking Service":                       "подбор игроков",
	"Find Session":                                   "поиск сессии",
	"Query Session Encryption Key":                   "получение ключа сессии",
	"Query User Session ID Tokens":                   "получение токенов сессии",
	"Reserve Position Within Existing Session":       "бронирование места в сессии",
	"Refresh Auth Tokens":                            "обновление авторизации",
	"Join Session":                                   "подключение к сессии",
	"Download Content":                               "загрузка контента",
	"Wait For Server Initialization":                 "ожидание запуска сервера",
	"Wait For Non Local Party Members Before Travel": "ожидание участников группы",
	"Loading Screen":                                 "экран загрузки",
	"Travel To Session":                              "переход в игру",
}

func KnownFailure(stage string) bool {
	if stage == "неизвестный этап входа" {
		return true
	}
	for _, name := range FortniteStages {
		if name == stage {
			return true
		}
	}
	return false
}

type Event struct {
	RegionInfo
	FailedAt                               string    `json:",omitempty"`
	Mode                                   string    `json:",omitempty"`
	Region                                 string    `json:",omitempty"`
	Attempt                                int       `json:",omitempty"`
	ElapsedSec                             int       `json:",omitempty"`
	Evidence                               string    `json:",omitempty"`
	Repair                                 bool      `json:",omitempty"`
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
	if r.RelayOut < 0 || r.RelayIn < 0 || (r.CurrentRegion != nil && !r.CurrentRegion.valid()) {
		return false
	}
	if !release.MatchString(r.Version) || len(r.Events) > 16 || len(r.Events) == 0 && !r.Checked || r.LossPct < 0 || r.LossPct > 100 {
		return false
	}
	for _, n := range []int{r.Nodes, r.DirectMS, r.VPNMS, r.JitterMS} {
		if n < 0 || n > 100000 {
			return false
		}
	}
	switch r.LogState {
	case "", "нет данных", "читается", "нет свежих записей", "недоступен":
	default:
		return false
	}
	if s := r.Selection; s != nil {
		switch s.Relay {
		case "не требовался", "исключён после ошибки", "нет доступа", "нет ответа", "проверен", "проверка прервана":
		default:
			return false
		}
		for _, p := range []Probe{s.Direct, s.Warp, s.Masque} {
			if p.Sent < 0 || p.Sent > 10000 || p.Received < 0 || p.Received > p.Sent || p.MedianMS < 0 || p.MedianMS > 100000 || p.JitterMS < 0 || p.JitterMS > 100000 {
				return false
			}
		}
	}
	for _, e := range r.Events {
		if e.Attempt < 0 || e.Attempt > 100000 || e.ElapsedSec < 0 || e.ElapsedSec > 86400 {
			return false
		}
		if e.FailedAt != "" && !KnownFailure(e.FailedAt) {
			return false
		}
		switch e.Mode {
		case "", "КБ", "КБ без строительства", "творческая карта", "другой":
		default:
			return false
		}
		if !e.RegionInfo.valid() || (e.Region != "" && RegionName(e.Region) == "") {
			return false
		}
		switch e.Evidence {
		case "", "UDP не замечен", "отправка без ответа", "обмен в обе стороны", "ответы прекратились":
		default:
			return false
		}
		switch e.Stage {
		case "Ошибка подключения", "Подключение включено", "Поиск матча", "Сессия найдена", "Переход в игру", "Вход подтверждён", "Ошибка входа", "Нет ответов", "Игра до запуска", "Возврат в лобби", "Ошибка загрузки при входе", "Итоги этапа", "Задержка загрузки", "Загрузка восстановилась":
		default:
			return false
		}
		switch e.Route {
		case "напрямую", "WARP", "MASQUE", "через ВПН", "неизвестно":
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
