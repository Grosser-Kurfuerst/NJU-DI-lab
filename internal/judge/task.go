package judge

import "io"

// 评测模式（与 experiments.eval_mode 取值一致）。
const (
	ModeOnline  = "ONLINE"
	ModeOffline = "OFFLINE"
)

// FileStore 是评测期读取提交文件的只读接口，由文件存储实现。
// 策略自行打开并关闭文件，避免把最多 20MB 的 CSV 一次性读入内存。
type FileStore interface {
	OpenRead(relPath string) (io.ReadCloser, error)
}

// Task 是一次评测所需的全部不可变输入，由 service 在领取任务后按入队快照装配。
type Task struct {
	Mode              string
	Payload           TestUnitPayload
	WatermarkExpected []string
	Watermark         []byte
	Endpoint          *Endpoint
	Auth              *Auth
	Files             FileStore
	OfflineCSV        map[string]string
}

// Claimed 是队列领取结果，标识一次唯一的评测尝试。
type Claimed struct {
	SubmissionID int64
	ExperimentID int64
	GroupID      int64
	RunSeq       int
}

// Outcome 是一次评测的执行结果；终态名称由调用方按分数映射。
type Outcome struct {
	Claimed
	Results     []CheckResultItem
	Awarded     float64
	Total       float64
	TimedOut    bool
	SystemError string
}
