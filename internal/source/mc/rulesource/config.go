package rulesource

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"ammusic/internal/source/mc/crawler"
)

// Config is a JSON-friendly description of one HTML source. Selectors are CSS
// selectors; append @attr to read an attribute, e.g. "a.title@href" or
// "img.cover@data-src". An empty title selector reads the element's text.
type Config struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Kind         string            `json:"kind"` // novel|manga
	BaseURL      string            `json:"base_url"`
	Hosts        []string          `json:"hosts,omitempty"`
	PathPrefixes []string          `json:"path_prefixes,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`

	Search  *SearchConfig `json:"search,omitempty"`
	Book    BookConfig    `json:"book"`
	Chapter ChapterConfig `json:"chapter"`
}

type SearchConfig struct {
	URLTemplate string `json:"url_template"`
	Item        string `json:"item"`
	ID          string `json:"id,omitempty"`
	Title       string `json:"title,omitempty"`
	URL         string `json:"url,omitempty"`
	Author      string `json:"author,omitempty"`
	Cover       string `json:"cover,omitempty"`
	Description string `json:"description,omitempty"`
}

type BookConfig struct {
	URLTemplate string            `json:"url_template,omitempty"`
	ID          string            `json:"id,omitempty"`
	Title       string            `json:"title,omitempty"`
	Author      string            `json:"author,omitempty"`
	Description string            `json:"description,omitempty"`
	Cover       string            `json:"cover,omitempty"`
	Status      string            `json:"status,omitempty"`
	Tags        string            `json:"tags,omitempty"`
	Chapters    ChapterListConfig `json:"chapters"`
	MaxPages    int               `json:"max_pages,omitempty"`
}

type ChapterListConfig struct {
	Item   string `json:"item"`
	ID     string `json:"id,omitempty"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	Number string `json:"number,omitempty"`
	Volume string `json:"volume,omitempty"`
	Locked string `json:"locked,omitempty"`
	Next   string `json:"next,omitempty"`
}

type ChapterConfig struct {
	URLTemplate string `json:"url_template,omitempty"`
	Title       string `json:"title,omitempty"`
	Text        string `json:"text,omitempty"`
	Pages       string `json:"pages,omitempty"`
	PageAttr    string `json:"page_attr,omitempty"`
	Next        string `json:"next,omitempty"`
	MaxPages    int    `json:"max_pages,omitempty"`
}

func LoadConfigs(path string) ([]Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	data = bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
	if len(data) == 0 {
		return nil, fmt.Errorf("empty config file: %s", path)
	}

	var configs []Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if data[0] == '[' {
		if err := dec.Decode(&configs); err != nil {
			return nil, fmt.Errorf("decode %s: %w", path, err)
		}
	} else {
		var wrapper struct {
			Sources []Config `json:"sources"`
		}
		if err := dec.Decode(&wrapper); err != nil {
			return nil, fmt.Errorf("decode %s: %w", path, err)
		}
		configs = wrapper.Sources
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("decode %s: trailing JSON value", path)
	}
	if len(configs) == 0 {
		return nil, fmt.Errorf("no sources in %s", path)
	}
	for i := range configs {
		if err := configs[i].Validate(); err != nil {
			return nil, fmt.Errorf("source[%d]: %w", i, err)
		}
	}
	return configs, nil
}

// Validate checks the mandatory fields and applies small defaults.
func (c *Config) Validate() error {
	c.ID = strings.TrimSpace(c.ID)
	c.Name = strings.TrimSpace(c.Name)
	c.Kind = strings.TrimSpace(c.Kind)
	c.BaseURL = strings.TrimSpace(c.BaseURL)
	if c.ID == "" {
		return fmt.Errorf("id is required")
	}
	if c.Name == "" {
		c.Name = c.ID
	}
	if !crawler.Kind(c.Kind).Valid() {
		return fmt.Errorf("kind must be novel or manga, got %q", c.Kind)
	}
	base, err := url.Parse(c.BaseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return fmt.Errorf("base_url must be an absolute http(s) url, got %q", c.BaseURL)
	}
	if len(c.Hosts) == 0 {
		c.Hosts = []string{base.Hostname()}
	}
	if c.Search != nil {
		if strings.TrimSpace(c.Search.URLTemplate) == "" {
			return fmt.Errorf("search.url_template is required")
		}
		if strings.TrimSpace(c.Search.Item) == "" {
			return fmt.Errorf("search.item is required")
		}
	}
	if strings.TrimSpace(c.Book.Title) == "" {
		c.Book.Title = "h1"
	}
	if strings.TrimSpace(c.Book.Chapters.Item) == "" {
		return fmt.Errorf("book.chapters.item is required")
	}
	if strings.TrimSpace(c.Chapter.Text) == "" && strings.TrimSpace(c.Chapter.Pages) == "" {
		return fmt.Errorf("chapter.text or chapter.pages is required")
	}
	return nil
}
