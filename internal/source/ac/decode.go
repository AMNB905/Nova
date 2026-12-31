package ac

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// The JSON shapes below mirror what the Python clone (clone/upstream.py) returns:
// protobuf field names in snake_case, default-valued scalar fields omitted.

type BangumiListItem struct {
	ID            uint32  `json:"id,omitempty"`
	Title         string  `json:"title,omitempty"`
	Episode       uint32  `json:"episode,omitempty"`
	EpisodesTotal uint32  `json:"episodes_total,omitempty"`
	Status        string  `json:"status,omitempty"`
	Date          float64 `json:"date,omitempty"`
	Image         string  `json:"image,omitempty"`
	Tagline       string  `json:"tagline,omitempty"`
}

type BangumiList struct {
	Data []BangumiListItem `json:"data"`
	Prev uint32            `json:"prev"`
	Next uint32            `json:"next"`
}

func decodeBangumiList(raw []byte) (BangumiList, error) {
	out := BangumiList{Data: []BangumiListItem{}}
	fields, err := parseWire(raw)
	if err != nil {
		return out, err
	}
	for _, f := range fields {
		switch {
		case f.num == 1 && f.typ == 2:
			item, err := decodeBangumiListItem(f.b)
			if err != nil {
				return out, err
			}
			out.Data = append(out.Data, item)
		case f.num == 2 && f.typ == 0:
			out.Prev = uint32(f.u64)
		case f.num == 3 && f.typ == 0:
			out.Next = uint32(f.u64)
		}
	}
	return out, nil
}

func decodeBangumiListItem(raw []byte) (BangumiListItem, error) {
	var out BangumiListItem
	fields, err := parseWire(raw)
	if err != nil {
		return out, err
	}
	for _, f := range fields {
		switch f.num {
		case 1:
			out.ID = asUint32(f)
		case 2:
			out.Title = asString(f)
		case 3:
			out.Episode = asUint32(f)
		case 4:
			out.EpisodesTotal = asUint32(f)
		case 5:
			out.Status = asString(f)
		case 6:
			out.Date = asDouble(f)
		case 7:
			out.Image = asString(f)
		case 8:
			out.Tagline = asString(f)
		}
	}
	return out, nil
}

type LatestItem struct {
	Status   bool    `json:"status,omitempty"`
	ID       uint32  `json:"id,omitempty"`
	Ep       uint32  `json:"ep,omitempty"`
	Airdate  float64 `json:"airdate,omitempty"`
	Duration uint32  `json:"duration,omitempty"`
	Image    string  `json:"image,omitempty"`
	Title    string  `json:"title,omitempty"`
	Name     string  `json:"name,omitempty"`
}

type LatestList struct {
	Data []LatestItem `json:"data"`
}

func decodeLatest(raw []byte) (LatestList, error) {
	out := LatestList{Data: []LatestItem{}}
	fields, err := parseWire(raw)
	if err != nil {
		return out, err
	}
	for _, f := range fields {
		if f.num != 1 || f.typ != 2 {
			continue
		}
		var it LatestItem
		sub, err := parseWire(f.b)
		if err != nil {
			return out, err
		}
		for _, sf := range sub {
			switch sf.num {
			case 1:
				it.Status = asBool(sf)
			case 2:
				it.ID = asUint32(sf)
			case 3:
				it.Ep = asUint32(sf)
			case 4:
				it.Airdate = asDouble(sf)
			case 5:
				it.Duration = asUint32(sf)
			case 6:
				it.Image = asString(sf)
			case 7:
				it.Title = asString(sf)
			case 8:
				it.Name = asString(sf)
			}
		}
		out.Data = append(out.Data, it)
	}
	return out, nil
}

type EpisodeSite struct {
	Site string `json:"site,omitempty"`
	ID   string `json:"id,omitempty"`
}

type EpisodeRating struct {
	Site  string `json:"site,omitempty"`
	Score uint32 `json:"score,omitempty"`
	Count uint32 `json:"count,omitempty"`
}

type EpisodeItem struct {
	Status   bool            `json:"status,omitempty"`
	Sort     uint32          `json:"sort,omitempty"`
	Airdate  float64         `json:"airdate,omitempty"`
	Duration uint32          `json:"duration,omitempty"`
	Sites    []EpisodeSite   `json:"sites,omitempty"`
	Rating   []EpisodeRating `json:"rating,omitempty"`
	Image    string          `json:"image,omitempty"`
	Title    string          `json:"title,omitempty"`
	Overview string          `json:"overview,omitempty"`
}

type EpisodeList struct {
	Data []EpisodeItem `json:"data"`
}

func decodeEpisodes(raw []byte) (EpisodeList, error) {
	out := EpisodeList{Data: []EpisodeItem{}}
	fields, err := parseWire(raw)
	if err != nil {
		return out, err
	}
	for _, f := range fields {
		if f.num != 1 || f.typ != 2 {
			continue
		}
		var it EpisodeItem
		sub, err := parseWire(f.b)
		if err != nil {
			return out, err
		}
		for _, sf := range sub {
			switch sf.num {
			case 1:
				it.Status = asBool(sf)
			case 2:
				it.Sort = asUint32(sf)
			case 3:
				it.Airdate = asDouble(sf)
			case 4:
				it.Duration = asUint32(sf)
			case 5:
				if sf.typ == 2 {
					var site EpisodeSite
					pair, err := parseWire(sf.b)
					if err == nil {
						for _, pf := range pair {
							switch pf.num {
							case 1:
								site.Site = asString(pf)
							case 2:
								site.ID = asString(pf)
							}
						}
						it.Sites = append(it.Sites, site)
					}
				}
			case 6:
				if sf.typ == 2 {
					var rating EpisodeRating
					pair, err := parseWire(sf.b)
					if err == nil {
						for _, pf := range pair {
							switch pf.num {
							case 1:
								rating.Site = asString(pf)
							case 2:
								rating.Score = asUint32(pf)
							case 3:
								rating.Count = asUint32(pf)
							}
						}
						it.Rating = append(it.Rating, rating)
					}
				}
			case 7:
				it.Image = asString(sf)
			case 8:
				it.Title = asString(sf)
			case 9:
				it.Overview = asString(sf)
			}
		}
		out.Data = append(out.Data, it)
	}
	return out, nil
}

type RelatedItem struct {
	ID            uint32  `json:"id,omitempty"`
	Title         string  `json:"title,omitempty"`
	Name          string  `json:"name,omitempty"`
	Episode       uint32  `json:"episode,omitempty"`
	EpisodesTotal uint32  `json:"episodes_total,omitempty"`
	Status        string  `json:"status,omitempty"`
	Date          float64 `json:"date,omitempty"`
	Image         string  `json:"image,omitempty"`
	Tagline       string  `json:"tagline,omitempty"`
	Type          string  `json:"type,omitempty"`
}

type RelatedList struct {
	Data []RelatedItem `json:"data"`
}

func decodeRelated(raw []byte) (RelatedList, error) {
	out := RelatedList{Data: []RelatedItem{}}
	fields, err := parseWire(raw)
	if err != nil {
		return out, err
	}
	for _, f := range fields {
		if f.num != 1 || f.typ != 2 {
			continue
		}
		var it RelatedItem
		sub, err := parseWire(f.b)
		if err != nil {
			return out, err
		}
		for _, sf := range sub {
			switch sf.num {
			case 1:
				it.ID = asUint32(sf)
			case 2:
				it.Title = asString(sf)
			case 3:
				it.Name = asString(sf)
			case 4:
				it.Episode = asUint32(sf)
			case 5:
				it.EpisodesTotal = asUint32(sf)
			case 6:
				it.Status = asString(sf)
			case 7:
				it.Date = asDouble(sf)
			case 8:
				it.Image = asString(sf)
			case 9:
				it.Tagline = asString(sf)
			case 10:
				it.Type = asString(sf)
			}
		}
		out.Data = append(out.Data, it)
	}
	return out, nil
}

type PersonItem struct {
	ID    uint32 `json:"id,omitempty"`
	Name  string `json:"name,omitempty"`
	Image string `json:"image,omitempty"`
	Jobs  string `json:"jobs,omitempty"`
}

type PersonList struct {
	Data []PersonItem `json:"data"`
}

func decodePersons(raw []byte) (PersonList, error) {
	out := PersonList{Data: []PersonItem{}}
	fields, err := parseWire(raw)
	if err != nil {
		return out, err
	}
	for _, f := range fields {
		if f.num != 1 || f.typ != 2 {
			continue
		}
		var it PersonItem
		sub, err := parseWire(f.b)
		if err != nil {
			return out, err
		}
		for _, sf := range sub {
			switch sf.num {
			case 1:
				it.ID = asUint32(sf)
			case 2:
				it.Name = asString(sf)
			case 3:
				it.Image = asString(sf)
			case 4:
				it.Jobs = asString(sf)
			}
		}
		out.Data = append(out.Data, it)
	}
	return out, nil
}

type CharacterActor struct {
	ID    uint32 `json:"id,omitempty"`
	Name  string `json:"name,omitempty"`
	Image string `json:"image,omitempty"`
}

type CharacterItem struct {
	ID     uint32           `json:"id,omitempty"`
	Role   string           `json:"role,omitempty"`
	Name   string           `json:"name,omitempty"`
	Image  string           `json:"image,omitempty"`
	Actors []CharacterActor `json:"actors,omitempty"`
}

type CharacterList struct {
	Data []CharacterItem `json:"data"`
}

func decodeCharacters(raw []byte) (CharacterList, error) {
	out := CharacterList{Data: []CharacterItem{}}
	fields, err := parseWire(raw)
	if err != nil {
		return out, err
	}
	for _, f := range fields {
		if f.num != 1 || f.typ != 2 {
			continue
		}
		var it CharacterItem
		sub, err := parseWire(f.b)
		if err != nil {
			return out, err
		}
		for _, sf := range sub {
			switch sf.num {
			case 1:
				it.ID = asUint32(sf)
			case 2:
				it.Role = asString(sf)
			case 3:
				it.Name = asString(sf)
			case 4:
				it.Image = asString(sf)
			case 5:
				if sf.typ == 2 {
					var actor CharacterActor
					pair, err := parseWire(sf.b)
					if err == nil {
						for _, pf := range pair {
							switch pf.num {
							case 1:
								actor.ID = asUint32(pf)
							case 2:
								actor.Name = asString(pf)
							case 3:
								actor.Image = asString(pf)
							}
						}
						it.Actors = append(it.Actors, actor)
					}
				}
			}
		}
		out.Data = append(out.Data, it)
	}
	return out, nil
}

type VodItem struct {
	URL     string `json:"url"`
	RawURL  string `json:"rawUrl"`
	Sort    uint32 `json:"sort"`
	Type    string `json:"type"`
	Caption string `json:"caption"`
}

type VodList struct {
	Data []VodItem `json:"data"`
}

// decodeVod accepts either raw protobuf bytes or the upstream's JSON byte-walk
// array (`[10,24,122,...]`), which is how GET /vod encodes bangumi._vod.
func decodeVod(raw []byte) (VodList, error) {
	out := VodList{Data: []VodItem{}}
	buf := raw
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		var nums []int
		if err := json.Unmarshal([]byte(trimmed), &nums); err != nil {
			return out, err
		}
		b := make([]byte, 0, len(nums))
		for _, n := range nums {
			if n < 0 || n > 255 {
				continue
			}
			b = append(b, byte(n))
		}
		buf = b
	}
	fields, err := parseWire(buf)
	if err != nil {
		return out, err
	}
	for _, f := range fields {
		if f.num != 1 || f.typ != 2 {
			continue
		}
		var it VodItem
		sub, err := parseWire(f.b)
		if err != nil {
			return out, err
		}
		for _, sf := range sub {
			switch sf.num {
			case 1:
				it.RawURL = asString(sf)
			case 2:
				it.Sort = asUint32(sf)
			case 3:
				it.Type = asString(sf)
			case 4:
				it.Caption = asString(sf)
			}
		}
		it.URL = deobfuscateURL(it.RawURL)
		out.Data = append(out.Data, it)
	}
	return out, nil
}

// deobfuscateURL mirrors bangumi_vod/controller.dart's urlDecode: drop the
// character at index 3, then base64-decode.
func deobfuscateURL(s string) string {
	if len(s) < 4 {
		return s
	}
	cut := s[:3] + s[4:]
	if pad := len(cut) % 4; pad != 0 {
		cut += strings.Repeat("=", 4-pad)
	}
	dec, err := base64.StdEncoding.DecodeString(cut)
	if err != nil {
		if dec2, err2 := base64.RawStdEncoding.DecodeString(strings.TrimRight(cut, "=")); err2 == nil {
			return string(dec2)
		}
		return s
	}
	return string(dec)
}

type DanmakuItem struct {
	ID    string  `json:"id,omitempty"`
	Color string  `json:"color,omitempty"`
	Date  float64 `json:"date,omitempty"`
	Text  string  `json:"text,omitempty"`
	T     string  `json:"t,omitempty"`
	Time  float64 `json:"time,omitempty"`
	Type  uint32  `json:"type,omitempty"`
	From  string  `json:"from,omitempty"`
}

type DanmakuList struct {
	Data []DanmakuItem `json:"data"`
	Skip uint32        `json:"skip"`
}

func decodeDanmaku(raw []byte) (DanmakuList, error) {
	out := DanmakuList{Data: []DanmakuItem{}}
	fields, err := parseWire(raw)
	if err != nil {
		return out, err
	}
	for _, f := range fields {
		switch {
		case f.num == 1 && f.typ == 2:
			var it DanmakuItem
			sub, err := parseWire(f.b)
			if err != nil {
				return out, err
			}
			for _, sf := range sub {
				switch sf.num {
				case 1:
					it.ID = asString(sf)
				case 2:
					it.Color = asString(sf)
				case 3:
					it.Date = asDouble(sf)
				case 4:
					it.Text = asString(sf)
				case 5:
					it.T = asString(sf)
				case 6:
					it.Time = asDouble(sf)
				case 7:
					it.Type = asUint32(sf)
				case 8:
					it.From = asString(sf)
				}
			}
			out.Data = append(out.Data, it)
		case f.num == 2 && f.typ == 0:
			out.Skip = uint32(f.u64)
		}
	}
	return out, nil
}
