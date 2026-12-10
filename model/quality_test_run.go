package model

// Where a quality test was started from.
const (
	QualityTestSourceChannel  = "channel"  // an admin tested a saved channel
	QualityTestSourceEndpoint = "endpoint" // an admin tested an address that is not a channel
	QualityTestSourceVisitor  = "visitor"  // anyone tested an address on the public page
)

// QualityTestRun is one Claude quality test as it ended, kept to calibrate the
// scoring: the report and every check with its evidence. The keys of the test
// are masked out before it is saved.
type QualityTestRun struct {
	Id        int      `json:"id"`
	CreatedAt int64    `json:"created_at" gorm:"bigint;index"`
	Source    string   `json:"source" gorm:"size:16;index"`
	UserId    int      `json:"user_id" gorm:"index"`
	ChannelId int      `json:"channel_id" gorm:"index"`
	Endpoint  string   `json:"endpoint" gorm:"size:512"`
	Model     string   `json:"model" gorm:"size:128"`
	Level     string   `json:"level" gorm:"size:16;index"`
	Score     int      `json:"score"`
	Coverage  int      `json:"coverage"`
	Result    LongText `json:"result"`
}

func SaveQualityTestRun(run *QualityTestRun) error {
	return DB.Create(run).Error
}
