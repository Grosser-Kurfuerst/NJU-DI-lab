//go:build !race

package service

// raceInstrumented 标记当前测试未启用 -race，压测使用接近 20MB 的全量样本。
const raceInstrumented = false
