package dbTable

import "time"

type TemperatureStop struct {
	Temp  float64 `json:"temp"`
	Color string  `json:"color"`
}

type TemperatureColorsConfig struct {
	UseGradient bool              `json:"use_gradient"`
	Stops       []TemperatureStop `json:"stops"`
}

type ClientConfigItems struct {
	CountdownTarget      string `json:"countdown_target"`
	WeatherAlertOverride bool   `json:"weather_alert_override"`
	WeatherAlertBrief    bool   `json:"weather_alert_brief"`
	WeekDisplay          bool   `json:"week_display"`
	BannerText           string `json:"banner_text"`
	// EndBannerText 今日课程结束后覆盖课表位置显示的文案，留空则改为预览下一个有课日
	EndBannerText string `json:"end_banner_text"`
	// 放学后切换到预览课表前的过渡提示，每项支持多行（一行一条，按顺序播放）
	PreviewPromptTomorrow string                  `json:"preview_prompt_tomorrow"`
	PreviewPromptCrossday string                  `json:"preview_prompt_crossday"`
	PreviewPromptWeekend  string                  `json:"preview_prompt_weekend"`
	CSSStyle              map[string]string       `json:"css_style" gorm:"type:json;not null;serializer:json"`
	TemperatureColors     TemperatureColorsConfig `json:"temperature_colors" gorm:"type:json;serializer:json"`
	StartupBehavior       string                  `json:"startup_behavior" gorm:"default:'normal';size:20"`
}

type ClientConfig struct {
	ID        uint   `gorm:"primaryKey;autoIncrement;not null"`
	Namespace string `gorm:"uniqueIndex:idx_client_configs_school_grade_class,priority:1;not null;size:128;default:default"`
	School    string `gorm:"uniqueIndex:idx_client_configs_school_grade_class,priority:2;not null;size:50"`
	Grade     string `gorm:"uniqueIndex:idx_client_configs_school_grade_class,priority:3;not null;size:50"`
	Class     string `gorm:"uniqueIndex:idx_client_configs_school_grade_class,priority:4;not null;size:50"`
	ClientConfigItems
	// 客户端配置按班级存放，改动会改变下发的配置内容，因此参与版本计算
	UpdatedAt time.Time `json:"updated_at"`
}
