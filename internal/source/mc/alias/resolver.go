// Package alias resolves character names and colloquial titles into work
// titles that can be searched on novel/manga sources (AniList GraphQL plus a
// curated local table for common characters and typos).
package alias

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	defaultEndpoint  = "https://graphql.anilist.co"
	defaultCacheTTL  = 12 * time.Hour
	negativeCacheTTL = 15 * time.Minute
	maxCacheEntries  = 2048
	maxAliases       = 6
	requestTimeout   = 3500 * time.Millisecond
)

type Options struct {
	Endpoint string
	Client   *http.Client
}

type cacheEntry struct {
	aliases []string
	expires time.Time
}

type Resolver struct {
	endpoint string
	client   *http.Client

	mu    sync.RWMutex
	cache map[string]cacheEntry
}

func New(opts Options) *Resolver {
	endpoint := strings.TrimSpace(opts.Endpoint)
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: requestTimeout}
	}
	return &Resolver{
		endpoint: endpoint,
		client:   client,
		cache:    make(map[string]cacheEntry),
	}
}

// Expand returns additional search keywords for a character name, nickname or
// title. It never returns an error: on failure callers fall back to the
// original keyword only.
func (r *Resolver) Expand(ctx context.Context, keyword string) []string {
	if r == nil {
		return nil
	}
	keyword = strings.TrimSpace(keyword)
	key := normalize(keyword)
	if key == "" {
		return nil
	}
	if aliases, ok := r.fromCache(key); ok {
		return aliases
	}
	if aliases, ok := knownAliases[key]; ok {
		aliases = filterAliases(aliases, keyword)
		r.store(key, aliases, defaultCacheTTL)
		return aliases
	}
	callCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	aliases, err := r.queryAniList(callCtx, keyword)
	if err != nil {
		r.store(key, nil, negativeCacheTTL)
		return nil
	}
	aliases = filterAliases(aliases, keyword)
	ttl := defaultCacheTTL
	if len(aliases) == 0 {
		ttl = negativeCacheTTL
	}
	r.store(key, aliases, ttl)
	return aliases
}

func (r *Resolver) fromCache(key string) ([]string, bool) {
	r.mu.RLock()
	entry, ok := r.cache[key]
	r.mu.RUnlock()
	if !ok || time.Now().After(entry.expires) {
		return nil, false
	}
	return append([]string(nil), entry.aliases...), true
}

func (r *Resolver) store(key string, aliases []string, ttl time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cache) >= maxCacheEntries {
		now := time.Now()
		for k, entry := range r.cache {
			if now.After(entry.expires) {
				delete(r.cache, k)
			}
		}
		if len(r.cache) >= maxCacheEntries {
			for k := range r.cache {
				delete(r.cache, k)
				break
			}
		}
	}
	r.cache[key] = cacheEntry{aliases: append([]string(nil), aliases...), expires: time.Now().Add(ttl)}
}

const gqlQuery = `query ($q: String, $qt: String) {
  char: Page(page: 1, perPage: 3) {
    characters(search: $q) {
      name { full native alternative }
      media(perPage: 6) {
        nodes { type title { romaji english native } synonyms }
      }
    }
  }
  charT: Page(page: 1, perPage: 3) {
    characters(search: $qt) {
      name { full native alternative }
      media(perPage: 6) {
        nodes { type title { romaji english native } synonyms }
      }
    }
  }
  media: Page(page: 1, perPage: 3) {
    media(search: $q, type: MANGA) { title { romaji english native } synonyms }
  }
  mediaT: Page(page: 1, perPage: 3) {
    media(search: $qt, type: MANGA) { title { romaji english native } synonyms }
  }
}`

type gqlTitle struct {
	Romaji  string `json:"romaji"`
	English string `json:"english"`
	Native  string `json:"native"`
}

type gqlMediaNode struct {
	Type     string   `json:"type"`
	Title    gqlTitle `json:"title"`
	Synonyms []string `json:"synonyms"`
}

type gqlCharacter struct {
	Name struct {
		Full        string   `json:"full"`
		Native      string   `json:"native"`
		Alternative []string `json:"alternative"`
	} `json:"name"`
	Media struct {
		Nodes []gqlMediaNode `json:"nodes"`
	} `json:"media"`
}

type gqlPage struct {
	Characters []gqlCharacter `json:"characters"`
	Media      []gqlMediaNode `json:"media"`
}

type gqlResponse struct {
	Data struct {
		Char   gqlPage `json:"char"`
		CharT  gqlPage `json:"charT"`
		Media  gqlPage `json:"media"`
		MediaT gqlPage `json:"mediaT"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func (r *Resolver) queryAniList(ctx context.Context, keyword string) ([]string, error) {
	traditional := toTraditional(keyword)
	payload := map[string]any{
		"query": gqlQuery,
		"variables": map[string]string{
			"q":  keyword,
			"qt": traditional,
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Nova/1.0 (novel/manga metadata alias resolver)")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("anilist http %d", resp.StatusCode)
	}
	var decoded gqlResponse
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("decode anilist response: %w", err)
	}
	if len(decoded.Errors) > 0 && strings.TrimSpace(decoded.Errors[0].Message) != "" {
		return nil, fmt.Errorf("anilist: %s", decoded.Errors[0].Message)
	}
	var aliases []string
	needles := []string{normalize(keyword), normalize(traditional)}
	for _, page := range []gqlPage{decoded.Data.Char, decoded.Data.CharT} {
		for _, character := range page.Characters {
			if !characterMatches(character, needles) {
				continue
			}
			for _, node := range character.Media.Nodes {
				aliases = append(aliases, mediaTitles(node)...)
			}
		}
	}
	for _, page := range []gqlPage{decoded.Data.Media, decoded.Data.MediaT} {
		for _, node := range page.Media {
			aliases = append(aliases, mediaTitles(node)...)
		}
	}
	return aliases, nil
}

func characterMatches(character gqlCharacter, needles []string) bool {
	names := append([]string{character.Name.Full, character.Name.Native}, character.Name.Alternative...)
	for _, name := range names {
		normalized := normalize(name)
		if normalized == "" {
			continue
		}
		for _, needle := range needles {
			if needle == "" {
				continue
			}
			if strings.Contains(normalized, needle) || strings.Contains(needle, normalized) {
				return true
			}
		}
	}
	return false
}

func mediaTitles(node gqlMediaNode) []string {
	values := []string{node.Title.Native, node.Title.Romaji, node.Title.English}
	values = append(values, node.Synonyms...)
	return values
}

func filterAliases(candidates []string, original string) []string {
	origNorm := normalize(original)
	seen := map[string]struct{}{origNorm: {}}
	out := make([]string, 0, maxAliases)
	for _, candidate := range candidates {
		candidate = strings.Join(strings.Fields(candidate), " ")
		if candidate == "" {
			continue
		}
		norm := normalize(candidate)
		if len([]rune(norm)) < 2 || len([]rune(candidate)) > 80 {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, candidate)
		if len(out) >= maxAliases {
			break
		}
	}
	return out
}

func normalize(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(raw) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// knownAliases maps normalized character names / common misspellings to work
// titles. The Chinese title comes first so Chinese sources can match it.
var knownAliases = func() map[string][]string {
	works := map[string][]string{
		"租借女友":       {"租借女友", "Kanojo, Okarishimasu"},
		"咒术回战":       {"咒术回战", "Jujutsu Kaisen"},
		"电锯人":        {"电锯人", "Chainsaw Man"},
		"间谍过家家":      {"间谍过家家", "SPY x FAMILY"},
		"葬送的芙莉莲":     {"葬送的芙莉莲", "Sousou no Frieren", "Frieren: Beyond Journey's End"},
		"我推的孩子":      {"我推的孩子", "Oshi no Ko"},
		"鬼灭之刃":       {"鬼灭之刃", "Kimetsu no Yaiba", "Demon Slayer"},
		"海贼王":        {"海贼王", "One Piece"},
		"火影忍者":       {"火影忍者", "Naruto"},
		"进击的巨人":      {"进击的巨人", "Shingeki no Kyojin", "Attack on Titan"},
		"名侦探柯南":      {"名侦探柯南", "Detective Conan"},
		"从零开始的异世界生活": {"Re:从零开始的异世界生活", "Re:Zero kara Hajimeru Isekai Seikatsu"},
		"刀剑神域":       {"刀剑神域", "Sword Art Online"},
		"我的青春恋爱物语果然有问题":   {"我的青春恋爱物语果然有问题", "Yahari Ore no Seishun Love Comedy wa Machigatteiru"},
		"青春猪头少年不会梦到兔女郎学姐": {"青春猪头少年不会梦到兔女郎学姐", "Seishun Buta Yarou", "Rascal Does Not Dream of Bunny Girl Senpai"},
		"孤独摇滚":       {"孤独摇滚", "Bocchi the Rock!"},
		"叛逆的鲁路修":     {"叛逆的鲁路修", "Code Geass"},
		"约会大作战":      {"约会大作战", "Date A Live"},
		"魔法禁书目录":     {"魔法禁书目录", "A Certain Magical Index"},
		"某科学的超电磁炮":   {"某科学的超电磁炮", "Toaru Kagaku no Railgun"},
		"一拳超人":       {"一拳超人", "One Punch Man"},
		"死神":         {"死神", "BLEACH"},
		"都重生了谁考公务员啊": {"都重生了谁考公务员啊", "重生高考99天", "重生高考前99天"},
	}
	chars := map[string]string{
		"水源千鹤": "租借女友", "水源千鶴": "租借女友", "水原千鹤": "租借女友", "水原千鶴": "租借女友",
		"一之濑千鹤": "租借女友", "一之瀬千鶴": "租借女友", "千鹤": "租借女友",
		"五条悟": "咒术回战", "五條悟": "咒术回战", "虎杖悠仁": "咒术回战", "伏黑惠": "咒术回战",
		"电次": "电锯人", "電次": "电锯人", "玛奇玛": "电锯人", "瑪奇瑪": "电锯人", "帕瓦": "电锯人",
		"阿尼亚": "间谍过家家", "阿尼亞": "间谍过家家", "约尔": "间谍过家家", "约尔福杰": "间谍过家家",
		"芙莉莲": "葬送的芙莉莲", "芙莉蓮": "葬送的芙莉莲", "辛美尔": "葬送的芙莉莲",
		"星野爱": "我推的孩子", "星野愛": "我推的孩子", "阿库亚": "我推的孩子", "露比": "我推的孩子",
		"灶门炭治郎": "鬼灭之刃", "竈門炭治郎": "鬼灭之刃", "炭治郎": "鬼灭之刃", "祢豆子": "鬼灭之刃", "禰豆子": "鬼灭之刃",
		"路飞": "海贼王", "路飛": "海贼王", "蒙奇d路飞": "海贼王", "索隆": "海贼王", "娜美": "海贼王",
		"鸣人": "火影忍者", "鳴人": "火影忍者", "漩涡鸣人": "火影忍者", "宇智波佐助": "火影忍者", "佐助": "火影忍者", "卡卡西": "火影忍者",
		"艾伦": "进击的巨人", "艾倫": "进击的巨人", "艾伦耶格尔": "进击的巨人", "三笠": "进击的巨人", "利威尔": "进击的巨人",
		"柯南": "名侦探柯南", "江户川柯南": "名侦探柯南", "工藤新一": "名侦探柯南",
		"蕾姆": "从零开始的异世界生活", "菜月昴": "从零开始的异世界生活", "爱蜜莉雅": "从零开始的异世界生活",
		"亚丝娜": "刀剑神域", "亞絲娜": "刀剑神域", "桐人": "刀剑神域", "桐谷和人": "刀剑神域",
		"雪之下雪乃": "我的青春恋爱物语果然有问题", "比企谷八幡": "我的青春恋爱物语果然有问题", "由比滨结衣": "我的青春恋爱物语果然有问题",
		"樱岛麻衣": "青春猪头少年不会梦到兔女郎学姐", "櫻島麻衣": "青春猪头少年不会梦到兔女郎学姐", "梓川咲太": "青春猪头少年不会梦到兔女郎学姐",
		"后藤一里": "孤独摇滚", "後藤一里": "孤独摇滚", "波奇酱": "孤独摇滚", "喜多郁代": "孤独摇滚",
		"鲁路修": "叛逆的鲁路修", "魯路修": "叛逆的鲁路修", "c.c.": "叛逆的鲁路修",
		"时崎狂三": "约会大作战", "五河士道": "约会大作战", "夜刀神十香": "约会大作战",
		"御坂美琴": "魔法禁书目录", "上条当麻": "魔法禁书目录", "一方通行": "魔法禁书目录",
		"埼玉": "一拳超人", "杰诺斯": "一拳超人",
		"黑崎一护": "死神", "朽木露琪亚": "死神",
		"重生高考99天": "都重生了谁考公务员啊", "重生高考前99天": "都重生了谁考公务员啊", "重生高考九十九天": "都重生了谁考公务员啊",
		"重生高考99天柳岸花又明": "都重生了谁考公务员啊", "重生高考前99天柳岸花又明": "都重生了谁考公务员啊",
	}
	out := make(map[string][]string, len(chars))
	for name, work := range chars {
		titles := works[work]
		if len(titles) == 0 {
			titles = []string{work}
		}
		aliases := make([]string, 0, len(titles)+1)
		aliases = append(aliases, titles...)
		aliases = append(aliases, name)
		out[normalize(name)] = aliases
	}
	// Common romanized names for users who type English names.
	romanized := map[string]string{
		"chizuru mizuhara":   "租借女友",
		"mizuhara chizuru":   "租借女友",
		"ichinose chizuru":   "租借女友",
		"satoru gojo":        "咒术回战",
		"gojo satoru":        "咒术回战",
		"yuji itadori":       "咒术回战",
		"denji":              "电锯人",
		"makima":             "电锯人",
		"anya forger":        "间谍过家家",
		"frieren":            "葬送的芙莉莲",
		"ai hoshino":         "我推的孩子",
		"tanjiro kamado":     "鬼灭之刃",
		"nezuko kamado":      "鬼灭之刃",
		"monkey d. luffy":    "海贼王",
		"luffy":              "海贼王",
		"naruto uzumaki":     "火影忍者",
		"eren yeager":        "进击的巨人",
		"mikasa ackerman":    "进击的巨人",
		"conan edogawa":      "名侦探柯南",
		"rem":                "从零开始的异世界生活",
		"asuna yuuki":        "刀剑神域",
		"yukino yukinoshita": "我的青春恋爱物语果然有问题",
		"mai sakurajima":     "青春猪头少年不会梦到兔女郎学姐",
		"hitori gotoh":       "孤独摇滚",
	}
	for name, work := range romanized {
		titles := works[work]
		if len(titles) == 0 {
			titles = []string{work}
		}
		aliases := make([]string, 0, len(titles))
		aliases = append(aliases, titles...)
		out[normalize(name)] = aliases
	}
	return out
}()

var tradTable = func() map[rune]rune {
	pairs := []string{
		"鹤鶴", "条條", "祢禰", "门門", "灶竈", "伦倫", "亚亞", "丝絲", "樱櫻", "岛島",
		"后後", "莲蓮", "爱愛", "玛瑪", "电電", "飞飛", "鸣鳴", "陆陸", "恋戀", "泽澤",
		"优優", "纱紗", "雾霧", "结結", "缘緣", "织織", "风風", "龙龍", "马馬", "剑劍",
		"战戰", "记記", "时時", "间間", "宝寶", "见見", "长長", "滨濱", "叶葉", "轻輕",
		"广廣", "梦夢", "乡鄉", "书書", "画畫", "动動", "进進", "击擊", "侦偵", "从從",
		"异異", "术術", "约約", "会會", "谍諜", "辉輝", "宫宮", "边邊", "护護", "鲁魯",
		"儿兒", "头頭", "东東", "双雙", "发發", "变變", "声聲", "听聽", "灵靈", "气氣",
		"铁鐵", "银銀", "铜銅", "镜鏡", "医醫", "药藥", "华華", "国國", "丽麗", "红紅",
		"绿綠", "蓝藍", "黄黃", "凤鳳", "猫貓", "鱼魚", "鸟鳥", "钱錢", "财財", "贵貴",
		"买買", "卖賣", "车車", "轮輪", "转轉", "运運", "达達", "远遠", "过過", "还還",
		"这這", "里裡", "么麼", "无無", "为為", "与與", "专專", "业業", "两兩", "严嚴",
		"个個", "丰豐", "临臨", "举舉", "义義", "乌烏", "乐樂", "乔喬", "习習", "云雲",
		"产產", "亲親", "亿億", "仅僅", "仓倉", "仪儀", "们們", "价價", "众眾", "伞傘",
		"伟偉", "传傳", "伤傷", "伪偽", "体體", "佣傭", "侠俠", "侣侶", "侧側", "侨僑",
		"债債", "倾傾", "偿償", "储儲", "兑兌", "党黨", "兰蘭", "关關", "兴興", "养養",
		"兽獸", "内內", "写寫", "军軍", "农農", "冯馮", "冲衝", "决決", "况況", "冻凍",
		"净淨", "凉涼", "减減", "凑湊", "凛凜", "几幾", "凭憑", "凯凱", "凿鑿", "划劃",
		"刘劉", "则則", "刚剛", "创創", "删刪", "别別", "剂劑", "剧劇", "劝勸", "办辦",
		"务務", "励勵", "劲勁", "劳勞", "势勢", "勋勳", "区區", "协協", "单單", "卢盧",
		"卫衛", "厂廠", "厅廳", "历歷", "压壓", "厌厭", "厢廂", "厦廈", "厨廚", "县縣",
		"参參", "叙敘", "叠疊", "号號", "叹嘆", "吓嚇", "吴吳", "呕嘔", "员員", "呛嗆",
		"呜嗚", "咏詠", "响響", "哑啞", "哗嘩", "唤喚", "啧嘖", "喷噴", "嘱囑", "噜嚕",
		"嚣囂", "团團", "园園", "围圍", "图圖", "圆圓", "圣聖", "场場", "坏壞", "块塊",
		"坚堅", "坛壇", "坟墳", "坠墜", "垄壟", "垒壘", "垦墾", "垫墊", "墙牆", "壮壯",
		"壳殼", "壶壺", "处處", "备備", "复複", "够夠", "夹夾", "夺奪", "奋奮", "奖獎",
		"奥奧", "妇婦", "妈媽", "娱娛", "娄婁", "婴嬰", "娇嬌", "孙孫", "学學", "宁寧",
		"实實", "宠寵", "审審", "宪憲", "宽寬", "宾賓", "寝寢", "对對", "寻尋", "导導",
		"寿壽", "将將", "尔爾", "尘塵", "尝嘗", "尧堯", "尴尷", "尽盡", "层層", "屉屜",
		"届屆", "属屬", "屿嶼", "岁歲", "岂豈", "峡峽", "峦巒", "币幣", "帅帥", "师師",
		"帐帳", "帘簾", "带帶", "帮幫", "帧幀", "庐廬", "应應", "庙廟", "庞龐", "废廢",
		"开開", "弃棄", "张張", "弥彌", "弯彎", "弹彈", "强強", "归歸", "当當", "录錄",
		"彻徹", "径徑", "忆憶", "忧憂", "怀懷", "态態", "怜憐", "总總", "恒恆", "恳懇",
		"恼惱", "悬懸", "惊驚", "惧懼", "惨慘", "惩懲", "惭慚", "惯慣", "愿願", "慑懾",
		"懒懶", "戏戲", "户戶", "执執", "扩擴", "扫掃", "扬揚", "扰擾", "抢搶", "报報",
		"担擔", "拟擬", "拥擁", "拦攔", "拨撥", "择擇", "挂掛", "挡擋", "挣掙", "挤擠",
		"挥揮", "捞撈", "损損", "换換", "据據", "摄攝", "摆擺", "摇搖", "摊攤", "撑撐",
		"抚撫", "敌敵", "敛斂", "数數", "斋齋", "斗鬥", "断斷", "旧舊", "旷曠", "昼晝",
		"显顯", "晋晉", "晒曬", "晓曉", "晕暈", "暂暫", "屡屢", "崭嶄", "巩鞏", "庄",
		"庆慶", "库庫", "异異",
	}
	m := make(map[rune]rune)
	for _, pair := range pairs {
		rs := []rune(pair)
		if len(rs) == 2 && rs[0] != rs[1] {
			m[rs[0]] = rs[1]
		}
	}
	return m
}()

func toTraditional(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if mapped, ok := tradTable[r]; ok && mapped != r {
			b.WriteRune(mapped)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
