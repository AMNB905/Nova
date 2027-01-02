// Package rankdto 定义各音源排行榜目录的统一响应结构。
package rankdto

// Board 是排行榜目录中的单个榜单。字段同时供 App 的排行榜页展示。
type Board struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Group           int    `json:"group"`
	GroupName       string `json:"groupName"`
	Note            string `json:"note,omitempty"`
	Description     string `json:"description,omitempty"`
	Cover           string `json:"cover,omitempty"`
	UpdateFrequency string `json:"updateFrequency,omitempty"`
	TrackCount      int    `json:"trackCount,omitempty"`
	PlayCount       int64  `json:"playCount,omitempty"`
	UpdatedAt       string `json:"updatedAt,omitempty"`
}
