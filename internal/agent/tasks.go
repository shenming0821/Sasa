package agent

const MaxTaskSteps = 100

type TaskStep struct {
	Text   string `json:"step"`
	Status string `json:"status"`
}

type TaskList struct {
	Explanation string     `json:"explanation"`
	Steps       []TaskStep `json:"plan"`
}
