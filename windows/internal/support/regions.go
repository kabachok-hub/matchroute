package support

// Only these fixed labels may leave the PC. Never forward a raw attribute.
func RegionName(code string) string {
	switch code {
	case "AUTO":
		return "Авто"
	case "EU":
		return "Европа"
	case "NA":
		return "Северная Америка"
	case "NAE":
		return "Северная Америка (восток)"
	case "NAW":
		return "Северная Америка (запад)"
	case "NAC":
		return "Северная Америка (центр)"
	case "BR":
		return "Бразилия"
	case "ME":
		return "Ближний Восток"
	case "OCE":
		return "Океания"
	case "ASIA":
		return "Азия"
	}
	return ""
}

func KnownSite(s string) bool {
	switch s {
	case "DE", "GB", "FR", "VA", "OH", "IA", "TX", "NCAL", "MX", "OR", "SAO", "SYD", "TOK", "BAH", "MUM", "IL":
		return true
	}
	return false
}

type RegionInfo struct {
	UserRegion  string `json:",omitempty"`
	PartyRegion string `json:",omitempty"`
	BestRegion  string `json:",omitempty"`
	Site        string `json:",omitempty"`
}

func (r RegionInfo) valid() bool {
	for _, code := range []string{r.UserRegion, r.PartyRegion, r.BestRegion} {
		if code != "" && RegionName(code) == "" {
			return false
		}
	}
	return r.BestRegion != "AUTO" && (r.Site == "" || KnownSite(r.Site))
}
