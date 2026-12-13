//go:build race

package service

// raceInstrumented 标记当前测试在 -race 下运行：竞态检测会让吞吐下降一个数量级，
// 压测规模据此缩放，指标仍按非 race 全量样本验收。
const raceInstrumented = true
