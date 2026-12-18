// M3 前端可执行验证：直接导入生产模块，校验上传文件规则、凭据联动与请求载荷。
// 运行：npm run verify:m3-ui
import {
  checkCodeFile,
  checkOfflineReplacement,
  checkReportFile,
  checkWatermarkFile,
  matchesExtension,
  sumSelectedBytes,
} from '../src/utils/submissionUpload.ts'
import { buildSubmissionForm } from '../src/utils/submissionForm.ts'
import {
  canReuseCHAuth,
  evaluateIncrementalState,
  formatChangedFields,
  incrementalSummaryText,
  mergedOfflineCandidates,
  postReviewBadgeView,
  resolveInitialBaseSelection,
  resolveInitialEvalMode,
  resolveModeBaseSelection,
  shouldSendCHAuth,
} from '../src/utils/submissionUpdate.ts'
import {
  buildPingRequest,
  isStaleResponse,
  pingView,
  sameCredentials,
} from '../src/utils/clickHousePing.ts'
import { createPoller } from '../src/composables/usePolling.ts'
import { blobBusinessError, isForbiddenHandled } from '../src/api/http.ts'
import {
  businessCode,
  canSaveReview,
  conflictChoices,
  conflictSummary,
  currentMemberAdjustments,
  initialReviewForm,
  groupTotalScore,
  gradeObjectiveNote,
  ownershipConflicts,
  previewGroupObjective,
  reviewScoreView,
  reviewStatusView,
  toConflictResolutions,
} from '../src/utils/review.ts'
import { withInheritedSource as withReviewInheritedSource } from '../src/utils/review.ts'
import {
  isJudgeTerminal,
  isPendingStatus,
  isPureManualExperiment,
  judgeActionLabel,
  judgeScoreDisplay,
  listPollingInterval,
  newlyFinished,
  pollingInterval,
  scoreView,
  statusSnapshot,
  withInheritedSource,
} from '../src/utils/judgePolling.ts'

let failures = 0
function check(name, condition, detail) {
  if (condition) {
    console.log(`  ok  ${name}`)
    return
  }
  failures += 1
  console.error(`FAIL  ${name}${detail ? ` -> ${detail}` : ''}`)
}

function file(name, mb) {
  return { name, size: Math.round(mb * 1024 * 1024) }
}

const spec = {
  eval_mode: 'BOTH',
  requires_watermark: true,
  report_max_mb: 50,
  code_max_mb: 100,
  watermark_max_mb: 2,
  offline_csv_total_max_mb: 20,
  offline_slots: [
    {
      slot_key: 'tables_summary',
      filename: 'tables_summary.csv',
      required: true,
      max_rows: 500,
      columns: [{ name: 'table_name', type: 'TEXT', required: true }],
    },
  ],
}

console.log('文件规则（依据 submission_spec 上限）')
check('50MB 报告通过', checkReportFile(spec, file('报告.pdf', 50)).ok)
check('51MB 报告被拒绝', !checkReportFile(spec, file('报告.pdf', 51)).ok)
check(
  '51MB 报告提示含上限',
  checkReportFile(spec, file('报告.pdf', 51)).message?.includes('50MB') === true,
)
check('.dat 报告被拒绝', !checkReportFile(spec, file('报告.dat', 1)).ok)
check('大写 .PDF 通过', checkReportFile(spec, file('报告.PDF', 1)).ok)
check('.zip/.tar.gz/.tgz 源码通过', ['.zip', '.tar.gz', '.tgz'].every((ext) =>
  checkCodeFile(spec, file(`code${ext}`, 10)).ok,
))
check('.rar 源码被拒绝', !checkCodeFile(spec, file('code.rar', 1)).ok)
check('101MB 源码被拒绝', !checkCodeFile(spec, file('code.zip', 101)).ok)
check('.txt 水印通过', checkWatermarkFile(spec, file('wm.txt', 1)).ok)
check('.dat 水印与 3MB 水印被拒绝', !checkWatermarkFile(spec, file('wm.dat', 1)).ok &&
  !checkWatermarkFile(spec, file('wm.txt', 3)).ok)
check('.csv 槽位通过', checkOfflineReplacement(spec, {}, 'tables_summary', file('t.csv', 1)).ok)
check('.dat 槽位被拒绝', !checkOfflineReplacement(spec, {}, 'tables_summary', file('t.dat', 1)).ok)
check('扩展名匹配忽略大小写', matchesExtension('A.CSV', ['.csv']))

console.log('离线槽位替换（不得重复扣减旧文件）')
const selectedA = { name: 'tables_summary.csv', size: 8 * 1024 * 1024 }
const selectedB = { name: 'orders.csv', size: 12 * 1024 * 1024 }
const selection = { tables_summary: selectedA, orders: selectedB }
check('两个文件合计 20MB', sumSelectedBytes(selection) === 20 * 1024 * 1024)
check(
  'A→15MB 后合计 27MB 被拒绝',
  !checkOfflineReplacement(spec, selection, 'tables_summary', file('tables_summary.csv', 15)).ok,
)
check(
  'A→8MB 保持 20MB 允许',
  checkOfflineReplacement(spec, selection, 'tables_summary', file('tables_summary.csv', 8)).ok,
)
check(
  'B→13MB 后合计 21MB 被拒绝',
  !checkOfflineReplacement(spec, selection, 'orders', file('orders.csv', 13)).ok,
)
check(
  '槽位为空时按其余文件合计判断',
  checkOfflineReplacement(spec, { orders: selectedB }, 'tables_summary', file('tables_summary.csv', 8)).ok,
)

console.log('预检与正式提交使用同一份凭据')
const typed = { database: 'classdb', username: 'reader', password: ' p@ss ' }
const pingRequest = buildPingRequest(42, typed)
const report = new File(['%PDF-1.4'], '报告.PDF', { type: 'application/pdf' })
const code = new File(['PK'], 'code.zip')
const form = buildSubmissionForm({
  usedEvalMode: 'ONLINE',
  report,
  code,
  chDatabase: typed.database,
  chUsername: typed.username,
  chPassword: typed.password,
  offlineCSV: {},
})
check('提交表单数据库名与预检一致', form.get('ch_database') === pingRequest.database)
check('提交表单用户名与预检一致', form.get('ch_username') === pingRequest.username)
check('提交表单密码与预检一致且原值提交', form.get('ch_password') === pingRequest.password)
check('预检密码未被裁剪', pingRequest.password === typed.password)
check('提交表单包含报告与源码', form.get('report')?.name === '报告.PDF' && form.get('code')?.name === 'code.zip')
check('提交模式字段正确', form.get('used_eval_mode') === 'ONLINE')
const offlineForm = buildSubmissionForm({
  usedEvalMode: 'OFFLINE',
  report,
  code,
  chDatabase: typed.database,
  chUsername: typed.username,
  chPassword: typed.password,
  offlineCSV: { tables_summary: new File(['a,b'], 'tables_summary.csv') },
})
check('离线提交不外传凭据字段', !offlineForm.has('ch_database') && !offlineForm.has('ch_password'))
check('离线槽位以 csv_<slot> 字段提交', offlineForm.get('csv_tables_summary')?.name === 'tables_summary.csv')
const envPing = buildPingRequest(undefined, typed)
check('MyEnv 入口不带 experiment_id', !('experiment_id' in envPing))
check('MyEnv 入口凭据与提交一致', envPing.database === form.get('ch_database'))

console.log('凭据变化使旧预检失效')
check('相同凭据不失效', sameCredentials(typed, { ...typed }))
check('改数据库后失效', !sameCredentials(typed, { ...typed, database: 'other' }))
check('改用户名后失效', !sameCredentials(typed, { ...typed, username: 'other' }))
check('改密码后失效', isStaleResponse(typed, { ...typed, password: 'changed' }))
check('未变更时不失效', !isStaleResponse(typed, { ...typed }))

console.log('预检结果展示')
const okView = pingView({ ok: true, stage: 'TABLES', matched_count: 2, total_expected: 2 })
const warnView = pingView({
  ok: true,
  stage: 'TABLES',
  matched_count: 1,
  total_expected: 2,
  missing_tables: ['dm_v_tr_etc_mx'],
})
const badView = pingView({ ok: false, stage: 'AUTH', matched_count: 0, total_expected: 0, message: 'x' })
check('全部匹配为成功态', okView.state === 'ok' && okView.title === '预检通过')
check('缺表为警告态并列出表名', warnView.state === 'warn' && warnView.missingText.includes('dm_v_tr_etc_mx'))
check('连接/认证失败为错误态', badView.state === 'bad' && badView.title === '预检失败')

console.log('评测轮询间隔与过期响应')
check('QUEUED 每 3s 轮询', pollingInterval('QUEUED') === 3000)
check('TESTING 每 1s 轮询', pollingInterval('TESTING') === 1000)
check('终态停止轮询', pollingInterval('PASSED') === null && pollingInterval('NOT_TESTED') === null)
check('列表按最紧间隔轮询', listPollingInterval([{ test_status: 'QUEUED' }, { test_status: 'TESTING' }]) === 1000)
check('无在途任务时停止轮询', listPollingInterval([{ test_status: 'FAILED' }]) === null)
check('在途状态判定', isPendingStatus('QUEUED') && isPendingStatus('TESTING') && !isPendingStatus('PASSED'))
check('终态判定', isJudgeTerminal('FAILED') && isJudgeTerminal('SYSTEM_ERROR') && !isJudgeTerminal('TESTING'))
const before = statusSnapshot([{ id: 1, test_status: 'TESTING' }, { id: 2, test_status: 'TESTING' }])
check(
  '完成后识别刚结束的提交',
  JSON.stringify(newlyFinished(before, [
    { id: 1, test_status: 'PASSED' },
    { id: 2, test_status: 'TESTING' },
  ])) === '[1]',
)

console.log('测试/重测操作可用性')
check('未测试显示开始测试', judgeActionLabel('NOT_TESTED') === '开始测试')
check('终态显示重新测试', judgeActionLabel('FAILED') === '重新测试')
check('排队与评测中不可触发', judgeActionLabel('QUEUED') === null && judgeActionLabel('TESTING') === null)
check(
  '纯人工实验不提供自动评测',
  isPureManualExperiment({ auto_max_score: 0, test_unit_id: null }) &&
    !isPureManualExperiment({ auto_max_score: 30, test_unit_id: 1 }),
)

console.log('客观分口径（未评测/有效零分/历史有效成绩/最新分/批阅时客观分）')
const unreviewed = { test_status: 'NOT_TESTED', auto_score: 0, valid_run_seq: null, graded_auto_score: null, reviewed_at: null }
check('未评测显示未评测', scoreView(unreviewed).main === '-' && scoreView(unreviewed).note === '未评测')
const zero = { test_status: 'FAILED', auto_score: 0, valid_run_seq: 1, graded_auto_score: null, reviewed_at: null }
check('有效零分单独标注', scoreView(zero).note === '有效零分' && scoreView(zero).main === '0')
const retesting = { test_status: 'QUEUED', auto_score: 30, valid_run_seq: 1, graded_auto_score: null, reviewed_at: null }
check('重测中显示历史有效成绩', scoreView(retesting).main === '30' && scoreView(retesting).note.includes('重测中'))
const failedRetest = { test_status: 'SYSTEM_ERROR', auto_score: 30, valid_run_seq: 1, graded_auto_score: null, reviewed_at: null }
check(
  '系统异常保留历史有效成绩',
  scoreView(failedRetest).main === '30' && scoreView(failedRetest).tone === 'danger',
)
const noValid = { test_status: 'SYSTEM_ERROR', auto_score: 0, valid_run_seq: null, graded_auto_score: null, reviewed_at: null }
check('无有效成绩的系统异常不显示 0 分', scoreView(noValid).main === '-' && scoreView(noValid).note.includes('系统异常'))
const reviewed = { test_status: 'PASSED', auto_score: 30, valid_run_seq: 2, graded_auto_score: 28, reviewed_at: '2026-01-01T00:00:00Z' }
check('批阅时客观分与最近一次评测分分开标注', scoreView(reviewed).note.includes('批阅时 28'))
const latest = { test_status: 'PARTIAL_PASSED', auto_score: 20, valid_run_seq: 3, graded_auto_score: null, reviewed_at: null }
check('最新重测分标注来源', scoreView(latest).main === '20' && scoreView(latest).note === '最新评测')

console.log('评测明细弹窗分数口径')
const pendingResult = { auto_score: 0, valid_run_seq: null, validation_results: [] }
check(
  '未产生有效成绩不显示 0/0',
  judgeScoreDisplay(pendingResult).main === '-' && judgeScoreDisplay(pendingResult).total === '',
)
const scoredResult = {
  auto_score: 10,
  valid_run_seq: 2,
  validation_results: [{ score: 10 }, { score: 20 }],
}
check(
  '有效成绩显示分数与规则总分',
  judgeScoreDisplay(scoredResult).main === '10' && judgeScoreDisplay(scoredResult).total === '/ 30',
)

console.log('轮询生命周期（假时钟驱动真实调度器）')
function fakeClock() {
  let now = 0
  let nextId = 1
  const timers = new Map()
  const clock = {
    scheduled: [],
    api: {
      setTimeout(callback, ms) {
        const id = nextId++
        clock.scheduled.push(ms)
        timers.set(id, { at: now + ms, callback, ms })
        return id
      },
      clearTimeout(id) {
        timers.delete(id)
      },
    },
    pending() {
      return timers.size
    },
    advance(ms) {
      const target = now + ms
      for (;;) {
        const due = [...timers.entries()]
          .filter(([, timer]) => timer.at <= target)
          .sort((a, b) => a[1].at - b[1].at)[0]
        if (!due) break
        const [id, timer] = due
        timers.delete(id)
        now = timer.at
        timer.callback()
      }
      now = target
    },
  }
  return clock
}

async function flush() {
  for (let i = 0; i < 5; i += 1) await new Promise((resolve) => setImmediate(resolve))
}

{
  const clock = fakeClock()
  const responses = ['QUEUED', 'TESTING', 'PASSED']
  const seen = []
  let fetches = 0
  const poller = createPoller(
    {
      fetcher: async () => {
        fetches += 1
        return { status: responses[Math.min(fetches - 1, responses.length - 1)] }
      },
      interval: (data) => pollingInterval(data.status),
      onData: (data) => seen.push(data.status),
    },
    clock.api,
  )
  poller.start()
  await flush()
  check('start 立即拉取一次', fetches === 1 && seen[0] === 'QUEUED')
  check('QUEUED 排程 3s', clock.scheduled[0] === 3000 && poller.isActive())
  clock.advance(3000)
  await flush()
  check('TESTING 排程 1s', clock.scheduled[1] === 1000 && seen[1] === 'TESTING')
  clock.advance(1000)
  await flush()
  check('终态停止轮询', seen[2] === 'PASSED' && clock.pending() === 0 && !poller.isActive())

  poller.stop()
  check('stop 后无残留定时器', clock.pending() === 0)

  poller.resume({ status: 'TESTING' })
  check('resume 按 TESTING 恢复 1s 轮询', clock.pending() === 1 && poller.isActive())
  clock.advance(1000)
  await flush()
  check('resume 后继续拉取', fetches === 4)
  poller.stop()

  let resolveStale = null
  const stalePoller = createPoller(
    {
      fetcher: () => new Promise((resolve) => {
        resolveStale = resolve
      }),
      interval: () => 1000,
      onData: () => {
        throw new Error('过期响应不应回调')
      },
    },
    clock.api,
  )
  stalePoller.start()
  stalePoller.stop()
  resolveStale({ status: 'TESTING' })
  await flush()
  check('stop 后丢弃在途响应', clock.pending() === 0 && !stalePoller.isActive())

  stalePoller.dispose()
  stalePoller.resume({ status: 'QUEUED' })
  stalePoller.start()
  check('dispose 后不可恢复', clock.pending() === 0 && !stalePoller.isActive())
}

console.log('批阅进度状态与分数口径')
check('已批阅为成功态', reviewStatusView('REVIEWED').label === '已批阅')
check('待批阅为警告态', reviewStatusView('PENDING_REVIEW').type === 'warning')
check('未提交为信息态', reviewStatusView('NOT_SUBMITTED').label === '未提交')

function reviewRecord(patch) {
  return {
    id: 1,
    test_status: 'PASSED',
    run_seq: 2,
    valid_run_seq: 2,
    auto_score: 30,
    graded_auto_score: null,
    graded_run_seq: null,
    reviewed_at: null,
    ...patch,
  }
}
const review_normal = reviewScoreView(reviewRecord({}), false)
check('正常有效评测可批阅', review_normal.canReview && review_normal.objective === 30)
check('有效零分标注来源', reviewScoreView(reviewRecord({ auto_score: 0 }), false).objectiveNote === '有效评测 0 分')
const review_retesting = reviewScoreView(reviewRecord({ test_status: 'TESTING', valid_run_seq: 1, auto_score: 28 }), false)
check(
  '重测中不可批阅且展示历史有效分',
  !review_retesting.canReview && review_retesting.objective === 28 && review_retesting.objectiveNote === '评测进行中，展示第 1 轮评测的有效得分',
)
const review_sysError = reviewScoreView(reviewRecord({ test_status: 'SYSTEM_ERROR', valid_run_seq: 1, auto_score: 28 }), false)
check(
  '系统异常保留有效分可批阅',
  review_sysError.canReview && review_sysError.objective === 28 && review_sysError.objectiveNote.includes('系统异常'),
)
const sysNoValid = reviewScoreView(reviewRecord({ test_status: 'SYSTEM_ERROR', valid_run_seq: null, auto_score: 0 }), false)
check(
  '无有效成绩的系统异常不可批阅且不显示 0',
  !sysNoValid.canReview && sysNoValid.objective === null,
)
const review_notTested = reviewScoreView(reviewRecord({ test_status: 'NOT_TESTED', valid_run_seq: null, auto_score: 0 }), false)
check('未测试不可批阅', !review_notTested.canReview && review_notTested.objective === null)
const review_pureManual = reviewScoreView(reviewRecord({ test_status: 'NOT_TESTED', valid_run_seq: null, auto_score: 0 }), true)
check('纯人工实验可直接批阅且客观分 0', review_pureManual.canReview && review_pureManual.objective === 0)
const review_reviewedRecord = reviewScoreView(reviewRecord({ reviewed_at: '2026-01-01T00:00:00Z', graded_auto_score: 24 }), false)
check('批阅时客观分与实时分分开返回', review_reviewedRecord.graded === 24 && review_reviewedRecord.objective === 30)

console.log('导出 JSON Blob 业务错误还原')
{
  const conflictBlob = new Blob(
    [JSON.stringify({
      code: 40911,
      message: '同一学生在多个小组存在已批阅成绩归属，请先裁定后再导出',
      details: {
        conflicts: [
          { student_id: '20260001', real_name: '张三', previous_group_no: 1, previous_group_id: 10, previous_submission_id: 5 },
          { student_id: '20260001', real_name: '张三', previous_group_no: 2, previous_group_id: 20, previous_submission_id: 9 },
        ],
      },
    })],
    { type: 'application/json' },
  )
  const restored = await blobBusinessError(conflictBlob)
  check('409 JSON Blob 还原业务码', restored?.businessCode === 40911)
  check('保留 message', restored?.message.includes('请先裁定'))
  check('保留 details.conflicts', restored?.details?.conflicts?.length === 2)
  check('还原后可提取冲突明细', ownershipConflicts(restored).length === 2)
  check('CSV Blob 不被误判为业务错误', (await blobBusinessError(new Blob(['a,b'], { type: 'text/csv' }))) === null)
  check('403 已处理标记可透传', isForbiddenHandled(Object.assign(new Error('x'), { __handled403: true })))
}

console.log('导出冲突提示文本')
{
  const summary = conflictSummary([
    { student_id: '20260001', real_name: '张三', previous_group_no: 1, previous_group_id: 10, previous_submission_id: 5 },
    { student_id: '20260001', real_name: '张三', previous_group_no: 2, previous_group_id: 20, previous_submission_id: 9 },
  ])
  check('冲突文本含姓名与学号', summary.includes('张三') && summary.includes('20260001'))
  check('冲突文本含两个小组与提交号', summary.includes('第 1 组') && summary.includes('第 2 组') &&
    summary.includes('#5') && summary.includes('#9'))
  check('空冲突返回空串', conflictSummary([]) === '')
}

console.log('评分草稿与必填校验')
const draftSource = {
  manual_score: 24,
  bonus_score: 2,
  review_comment: '原始评语',
  member_adjustments: { '7': { weight: 0.9, offset: 1 } },
}
const draft = initialReviewForm(draftSource)
check(
  '初始化沿用服务端评分与系数',
  draft.manualScore === 24 && draft.bonusScore === 2 && draft.reviewComment === '原始评语' &&
    draft.adjustments['7'].weight === 0.9,
)
draft.adjustments['7'].weight = 0.5
check('初始化拷贝系数不污染源对象', draftSource.member_adjustments['7'].weight === 0.9)
const emptyDraft = initialReviewForm({
  manual_score: null, bonus_score: 0, review_comment: '', member_adjustments: {},
})
check('未批阅时主观分留空', emptyDraft.manualScore === null)
check('未批阅时加分默认 0', emptyDraft.bonusScore === 0)
check(
  '服务端返回 null 加分时退回 0',
  initialReviewForm({
    manual_score: null, bonus_score: null, review_comment: '', member_adjustments: {},
  }).bonusScore === 0,
)
check('主观分留空禁止保存', !canSaveReview({ canReview: true }, null, 0))
check('手动清空加分后禁止保存', !canSaveReview({ canReview: true }, 10, null))
check('显式 0 分允许保存', canSaveReview({ canReview: true }, 0, 0))
check('不可批阅状态禁止保存', !canSaveReview({ canReview: false }, 10, 0))
check('无分数视图禁止保存', !canSaveReview(null, 10, 0))
check('加载未就绪禁止保存', !canSaveReview({ canReview: true }, 10, 0, false))
check('加载就绪且分值齐备允许保存', canSaveReview({ canReview: true }, 10, 0, true))

console.log('成员系数只保留在组成员')
{
  const stored = { '7': { weight: 0.9, offset: 1 }, '8': { weight: 1.1, offset: -2 } }
  const kept = currentMemberAdjustments(stored, [{ user_id: 7 }])
  check('调离成员的系数被剔除', !('8' in kept))
  check('在组成员系数原样保留', kept['7'].weight === 0.9 && kept['7'].offset === 1)
  const all = currentMemberAdjustments(stored, [{ user_id: 7 }, { user_id: 8 }])
  check('全部在组时全部保留', Object.keys(all).length === 2)
  check('无可调成员时返回空对象', JSON.stringify(currentMemberAdjustments(stored, [])) === '{}')
  kept['7'].weight = 0.5
  check('过滤结果不污染源数据', stored['7'].weight === 0.9)
}

console.log('批阅页总评预览与客观分来源')
check(
  '无有效客观分时预览为空',
  previewGroupObjective(null, 1, 60, 2, false).score === null &&
    previewGroupObjective(null, 1, 60, 2, false).sourceId === null,
)
const preview_pureManual = previewGroupObjective(0, 3, 60, 2, true)
check('纯人工预览固定 0 且来源当前提交', preview_pureManual.score === 0 && preview_pureManual.sourceId === 3)
const preview_self = previewGroupObjective(30, 3, 20, 2, false)
check('组最高不超过当前客观分时保留当前提交', preview_self.score === 30 && preview_self.sourceId === 3)
const preview_cross = previewGroupObjective(20, 3, 60, 2, false)
check('组最高更高时采用最高分与来源', preview_cross.score === 60 && preview_cross.sourceId === 2)
const preview_equal = previewGroupObjective(30, 3, 30, 2, false)
check('同分保留当前提交作为来源', preview_equal.score === 30 && preview_equal.sourceId === 3)
const preview_eps = previewGroupObjective(30, 3, 30 + 1e-7, 2, false)
check('容差内抖动不漂移来源', preview_eps.score === 30 && preview_eps.sourceId === 3)
const preview_noBest = previewGroupObjective(28, 5, null, null, false)
check('无组最高候选时使用当前客观分', preview_noBest.score === 28 && preview_noBest.sourceId === 5)
const preview_pureNull = previewGroupObjective(null, 5, 60, 2, true)
check('纯人工无当前客观分时预览仍为空', preview_pureNull.score === null && preview_pureNull.sourceId === null)

console.log('学生最终成绩客观分来源说明')
check(
  '同分同来源无附加说明',
  gradeObjectiveNote({ submission_id: 10, auto_score: 60, auto_source_submission_id: 10, graded_auto_score: 60 }) === '',
)
check(
  '跨版本更高分说明来源与批阅时分数',
  gradeObjectiveNote({ submission_id: 10, auto_score: 60, auto_source_submission_id: 12, graded_auto_score: 30 }) ===
    '来自 #12，批阅时 30',
)
check(
  '同版本更高分只说明批阅时分数',
  gradeObjectiveNote({ submission_id: 10, auto_score: 60, auto_source_submission_id: 10, graded_auto_score: 30 }) ===
    '批阅时 30',
)
check(
  '生效分等于批阅时分数无说明',
  gradeObjectiveNote({ submission_id: 10, auto_score: 40, auto_source_submission_id: 10, graded_auto_score: 40 }) === '',
)
check(
  '缺少生效客观分无说明',
  gradeObjectiveNote({ submission_id: 10, auto_score: null, auto_source_submission_id: null, graded_auto_score: 30 }) === '',
)
check(
  '缺少批阅时客观分无说明',
  gradeObjectiveNote({ submission_id: 10, auto_score: 30, auto_source_submission_id: 10, graded_auto_score: null }) === '',
)
check(
  '同分容差内不显示多余说明',
  gradeObjectiveNote({ submission_id: 10, auto_score: 30 + 1e-7, auto_source_submission_id: 10, graded_auto_score: 30 }) === '',
)
check(
  '来源为空但分数不同仍说明批阅时分数',
  gradeObjectiveNote({ submission_id: 10, auto_score: 40, auto_source_submission_id: null, graded_auto_score: 30 }) ===
    '批阅时 30',
)

console.log('小组总评与封顶')
check('无有效成绩时总评为空', groupTotalScore(null, 10, 5, 100) === null)
check('未封顶按原值求和', groupTotalScore(30, 10, 5, null) === 45)
check('封顶后取上限', groupTotalScore(30, 10, 5, 40) === 40)

console.log('40911 冲突裁定')
const conflictError = {
  response: {
    data: {
      code: 40911,
      details: {
        conflicts: [
          {
            student_id: '20260001',
            real_name: '张三',
            previous_group_no: 2,
            previous_group_id: 20,
            previous_submission_id: 99,
          },
        ],
      },
    },
  },
}
check('从 axios 错误提取业务码', businessCode(conflictError) === 40911)
check('从 blob 还原错误提取业务码', businessCode({ businessCode: 40910 }) === 40910)
const review_extracted = ownershipConflicts(conflictError)
check('提取冲突明细', review_extracted.length === 1 && review_extracted[0].previous_group_id === 20)
const review_choices = conflictChoices(review_extracted)
check('默认保留原组', review_choices[0].owner_group_id === 20)
review_choices[0].owner_group_id = 10
check(
  '裁定转换为接口载荷',
  JSON.stringify(toConflictResolutions(review_choices)) ===
    JSON.stringify([{ student_id: '20260001', owner_group_id: 10 }]),
)
check('非冲突错误无明细', ownershipConflicts(new Error('x')).length === 0)


console.log('增量提交表单（base_submission_id 与凭据发送条件）')
const incrementalReportForm = buildSubmissionForm({
  usedEvalMode: 'OFFLINE',
  baseSubmissionId: 5,
  report: new File(['%PDF-1.5'], 'v2.pdf', { type: 'application/pdf' }),
  code: null,
  offlineCSV: {},
})
check('增量提交附加 base_submission_id', incrementalReportForm.get('base_submission_id') === '5')
check('增量提交只附加本次替换的报告', incrementalReportForm.has('report') && !incrementalReportForm.has('code'))
check('离线增量不发送凭据字段', !incrementalReportForm.has('ch_database') && !incrementalReportForm.has('ch_password'))
check('增量提交仍发送 used_eval_mode', incrementalReportForm.get('used_eval_mode') === 'OFFLINE')
const incrementalOnlineReuseForm = buildSubmissionForm({
  usedEvalMode: 'ONLINE',
  baseSubmissionId: 7,
  sendCHAuth: false,
  chDatabase: 'di_lab',
  chUsername: 'reader',
  chPassword: 'secret',
  offlineCSV: {},
})
check(
  '在线增量沿用凭据时不发送 ch_*',
  !incrementalOnlineReuseForm.has('ch_database') && !incrementalOnlineReuseForm.has('ch_username'),
)
const incrementalOnlineSendForm = buildSubmissionForm({
  usedEvalMode: 'ONLINE',
  baseSubmissionId: 7,
  sendCHAuth: true,
  chDatabase: 'di_lab',
  chUsername: 'reader',
  chPassword: ' secret ',
  offlineCSV: {},
})
check(
  '在线增量更新凭据时发送 ch_* 且密码原值提交',
  incrementalOnlineSendForm.get('ch_database') === 'di_lab' &&
    incrementalOnlineSendForm.get('ch_username') === 'reader' &&
    incrementalOnlineSendForm.get('ch_password') === ' secret ',
)
check('全新在线提交保持旧行为发送 ch_*', form.has('ch_database') && form.get('ch_username') === 'reader')

console.log('增量提交纯函数（复用、模式、合并与缺项）')
const offlineBase = {
  id: 11,
  used_eval_mode: 'OFFLINE',
  has_ch_auth: false,
  report_filename: '报告.pdf',
  code_filename: 'code.zip',
  has_watermark: true,
  offline_files: {
    tables_summary: { path: 'x', filename: 'tables_summary.csv', size: 1024 * 1024 },
  },
  test_status: 'PASSED',
}
const onlineBase = {
  ...offlineBase,
  id: 12,
  used_eval_mode: 'ONLINE',
  has_ch_auth: true,
  offline_files: {},
}
check('在线基准有凭据可沿用', canReuseCHAuth(onlineBase))
check('离线基准无凭据不可沿用', !canReuseCHAuth(offlineBase))
check('无基准不可沿用凭据', !canReuseCHAuth(null))
check('离线模式不发送凭据', !shouldSendCHAuth(false, onlineBase, true))
check('在线沿用凭据时不发送', !shouldSendCHAuth(true, onlineBase, false))
check('在线勾选更新凭据时发送', shouldSendCHAuth(true, onlineBase, true))
check('基准离线在线提交必须发送凭据', shouldSendCHAuth(true, offlineBase, false))
check('全新在线提交必须发送凭据', shouldSendCHAuth(true, null, false))
check('纯人工初始模式固定离线', resolveInitialEvalMode({ ...spec, pure_manual: true }, onlineBase) === 'OFFLINE')
check('基准在线且规则支持保留在线', resolveInitialEvalMode(spec, onlineBase) === 'ONLINE')
check('基准离线且规则支持保留离线', resolveInitialEvalMode(spec, offlineBase) === 'OFFLINE')
check(
  '基准模式不受规则支持时回退规则支持模式',
  resolveInitialEvalMode({ ...spec, eval_mode: 'ONLINE' }, offlineBase) === 'ONLINE' &&
    resolveInitialEvalMode({ ...spec, eval_mode: 'OFFLINE' }, onlineBase) === 'OFFLINE',
)
check('全新提交按规则回退离线', resolveInitialEvalMode(spec, null) === 'OFFLINE')
check('仅在线规则回退在线', resolveInitialEvalMode({ ...spec, eval_mode: 'ONLINE' }, null) === 'ONLINE')

console.log('增量提交基准选择（首开、切换模式、显式基准与失败恢复）')
const historyRecords = [{ id: 30 }, { id: 20 }, { id: 10 }]
const initEmpty = resolveInitialBaseSelection([], null)
check(
  '无历史默认全新提交',
  initEmpty.submitMode === 'full' && initEmpty.baseSubmissionId === null && initEmpty.notice === '',
)
const initLatest = resolveInitialBaseSelection(historyRecords, null)
check(
  '有历史默认最近一次提交',
  initLatest.submitMode === 'incremental' &&
    initLatest.baseSubmissionId === 30 &&
    initLatest.notice === '',
)
const initExplicit = resolveInitialBaseSelection(historyRecords, 20)
check(
  '显式基准存在时选中该版本',
  initExplicit.baseSubmissionId === 20 && initExplicit.notice === '',
)
const initMissing = resolveInitialBaseSelection(historyRecords, 99)
check(
  '显式基准不存在时禁止回退最近一次提交',
  initMissing.submitMode === 'incremental' &&
    initMissing.baseSubmissionId === null &&
    initMissing.notice.includes('#99') &&
    initMissing.notice.includes('手动选择基准版本'),
)
const initMissingEmpty = resolveInitialBaseSelection([], 99)
check(
  '无历史且显式基准不存在时保持增量模式并提示切换全新提交',
  initMissingEmpty.submitMode === 'incremental' &&
    initMissingEmpty.baseSubmissionId === null &&
    initMissingEmpty.notice.includes('#99') &&
    initMissingEmpty.notice.includes('切换为全新提交'),
)
const modeFull = resolveModeBaseSelection('full', historyRecords, true, 20)
check(
  '切换全新提交清空基准与提示',
  modeFull.submitMode === 'full' && modeFull.baseSubmissionId === null && modeFull.notice === '',
)
const modeNotLoaded = resolveModeBaseSelection('incremental', [], false, 99)
check(
  '历史未加载完成不切换为全新提交且清空基准',
  modeNotLoaded.submitMode === 'incremental' &&
    modeNotLoaded.baseSubmissionId === null &&
    modeNotLoaded.notice === '',
)
const modeLatest = resolveModeBaseSelection('incremental', historyRecords, true, null)
check(
  '切回增量模式默认最近一次提交',
  modeLatest.baseSubmissionId === 30 && modeLatest.notice === '',
)
const modeMissing = resolveModeBaseSelection('incremental', historyRecords, true, 99)
check(
  '切回增量模式显式基准不存在不回退',
  modeMissing.baseSubmissionId === null && modeMissing.notice.includes('#99'),
)
const modeEmptyExplicit = resolveModeBaseSelection('incremental', [], true, 99)
check(
  '切回增量模式无历史且显式基准不存在给出提示',
  modeEmptyExplicit.baseSubmissionId === null && modeEmptyExplicit.notice.includes('切换为全新提交'),
)
const modeEmpty = resolveModeBaseSelection('incremental', [], true, null)
check(
  '切回增量模式无历史且无指定基准不提示',
  modeEmpty.baseSubmissionId === null && modeEmpty.notice === '',
)

const merged = mergedOfflineCandidates(spec, offlineBase, {})
check(
  '合并离线候选沿用基准槽位文件',
  merged.tables_summary?.name === 'tables_summary.csv' && merged.tables_summary?.size === 1024 * 1024,
)
const mergedOnlineBase = mergedOfflineCandidates(spec, onlineBase, {})
check('在线基准不合并离线文件', mergedOnlineBase.tables_summary === null)
const newCSV = { name: 'new.csv', size: 2 * 1024 * 1024 }
const mergedReplaced = mergedOfflineCandidates(spec, offlineBase, { tables_summary: newCSV })
check('本次新选槽位覆盖基准旧文件', mergedReplaced.tables_summary?.name === 'new.csv')

function incrementalInput(patch) {
  return {
    spec,
    submitMode: 'incremental',
    historyReady: true,
    base: offlineBase,
    evalMode: 'OFFLINE',
    report: null,
    code: null,
    watermark: null,
    replaceCHAuth: false,
    chDatabase: '',
    chUsername: '',
    offlineFiles: {},
    ...patch,
  }
}
const noChangeState = evaluateIncrementalState(incrementalInput({}))
check('空增量提交被禁止', !noChangeState.canSubmit && noChangeState.changedFields.length === 0)
check('沿用齐全时无缺项', noChangeState.missingItems.length === 0 && !noChangeState.offlineTotalExceeded)
const reportOnlyState = evaluateIncrementalState(
  incrementalInput({ report: { name: 'v2.pdf', size: 1024 } }),
)
check(
  '仅替换报告不触发重测',
  reportOnlyState.canSubmit && !reportOnlyState.evalChanged &&
    JSON.stringify(reportOnlyState.changedFields) === JSON.stringify(['report']),
)
const codeOnlyState = evaluateIncrementalState(
  incrementalInput({ code: { name: 'v2.zip', size: 1024 } }),
)
check(
  '仅替换源码不触发重测',
  codeOnlyState.canSubmit && !codeOnlyState.evalChanged &&
    JSON.stringify(codeOnlyState.changedFields) === JSON.stringify(['code']),
)
const csvOnlyState = evaluateIncrementalState(
  incrementalInput({
    offlineFiles: { tables_summary: { name: 't.csv', size: 2 * 1024 * 1024 } },
  }),
)
check(
  '仅替换离线 CSV 计入评测变更',
  csvOnlyState.canSubmit && csvOnlyState.evalChanged &&
    JSON.stringify(csvOnlyState.changedFields) === JSON.stringify(['csv:tables_summary']),
)

const twoSlotSpec = {
  ...spec,
  offline_slots: [
    { slot_key: 'beta', filename: 'beta.csv', required: true, max_rows: 10, columns: [] },
    { slot_key: 'alpha', filename: 'alpha.csv', required: true, max_rows: 10, columns: [] },
  ],
}
const twoSlotBase = {
  ...offlineBase,
  offline_files: {
    alpha: { path: 'a', filename: 'alpha.csv', size: 8 * 1024 * 1024 },
    beta: { path: 'b', filename: 'beta.csv', size: 12 * 1024 * 1024 },
  },
}
const boundary20 = evaluateIncrementalState(
  incrementalInput({ spec: twoSlotSpec, base: twoSlotBase }),
)
check(
  '沿用文件合计恰好 20MB 不超限且无缺项',
  !boundary20.offlineTotalExceeded && boundary20.missingItems.length === 0,
)
const replace15 = evaluateIncrementalState(
  incrementalInput({
    spec: twoSlotSpec,
    base: twoSlotBase,
    offlineFiles: { alpha: { name: 'alpha.csv', size: 15 * 1024 * 1024 } },
  }),
)
check(
  '替换槽位按新文件重算合计（15+12=27MB 超限）',
  replace15.offlineTotalExceeded && !replace15.canSubmit &&
    JSON.stringify(replace15.changedFields) === JSON.stringify(['csv:alpha']),
)
const replace8 = evaluateIncrementalState(
  incrementalInput({
    spec: twoSlotSpec,
    base: twoSlotBase,
    offlineFiles: { alpha: { name: 'alpha.csv', size: 8 * 1024 * 1024 } },
  }),
)
check('替换后合计恰好 20MB 允许', !replace8.offlineTotalExceeded && replace8.canSubmit)
const sortedSlots = evaluateIncrementalState(
  incrementalInput({
    spec: twoSlotSpec,
    base: twoSlotBase,
    offlineFiles: {
      beta: { name: 'beta.csv', size: 1024 },
      alpha: { name: 'alpha.csv', size: 1024 },
    },
  }),
)
check(
  '多个 CSV 槽位按字典序输出',
  JSON.stringify(sortedSlots.changedFields) === JSON.stringify(['csv:alpha', 'csv:beta']),
)
const noLimit = evaluateIncrementalState(
  incrementalInput({
    spec: { ...twoSlotSpec, offline_csv_total_max_mb: undefined },
    base: twoSlotBase,
    offlineFiles: { alpha: { name: 'alpha.csv', size: 100 * 1024 * 1024 } },
  }),
)
check('未配置 CSV 总上限视为不限', !noLimit.offlineTotalExceeded && noLimit.canSubmit)

const onlineReuseState = evaluateIncrementalState(
  incrementalInput({
    base: onlineBase,
    evalMode: 'ONLINE',
    report: { name: 'v2.pdf', size: 1024 },
  }),
)
check(
  '在线沿用凭据不算改动且可提交',
  onlineReuseState.canSubmit && !onlineReuseState.sendCHAuth &&
    JSON.stringify(onlineReuseState.changedFields) === JSON.stringify(['report']) &&
    !onlineReuseState.evalChanged,
)
const replaceCredsState = evaluateIncrementalState(
  incrementalInput({
    base: onlineBase,
    evalMode: 'ONLINE',
    report: { name: 'v2.pdf', size: 1024 },
    replaceCHAuth: true,
    chDatabase: '',
    chUsername: '',
  }),
)
check(
  '勾选更新凭据时缺数据库与用户名并计入改动',
  replaceCredsState.sendCHAuth && replaceCredsState.evalChanged &&
    replaceCredsState.missingItems.includes('ClickHouse 数据库名与用户名') &&
    replaceCredsState.changedFields.includes('ch_auth') && !replaceCredsState.canSubmit,
)
const onlineWithCreds = evaluateIncrementalState(
  incrementalInput({
    base: offlineBase,
    evalMode: 'ONLINE',
    chDatabase: 'di_lab',
    chUsername: 'reader',
  }),
)
check(
  '离线基准切在线发送凭据并计入模式与凭据改动',
  onlineWithCreds.sendCHAuth && onlineWithCreds.canSubmit &&
    JSON.stringify(onlineWithCreds.changedFields) === JSON.stringify(['mode', 'ch_auth']) &&
    onlineWithCreds.evalChanged,
)
const onlineSwitchOfflineState = evaluateIncrementalState(
  incrementalInput({ base: onlineBase, evalMode: 'OFFLINE', offlineFiles: {} }),
)
check(
  '在线基准切离线需补传必传 CSV',
  onlineSwitchOfflineState.missingItems.length === 1 &&
    onlineSwitchOfflineState.missingItems[0].includes('tables_summary.csv') &&
    !onlineSwitchOfflineState.canSubmit,
)
const pendingState = evaluateIncrementalState(
  incrementalInput({
    base: { ...offlineBase, test_status: 'QUEUED' },
    report: { name: 'v2.pdf', size: 1024 },
  }),
)
check('基准在途禁止提交', pendingState.basePending && !pendingState.canSubmit)
const notReadyState = evaluateIncrementalState(
  incrementalInput({ historyReady: false, report: { name: 'v2.pdf', size: 1024 } }),
)
check('历史未就绪禁止增量提交', !notReadyState.canSubmit)
const baseMissingState = evaluateIncrementalState(
  incrementalInput({ historyReady: true, base: null, report: { name: 'v2.pdf', size: 1024 } }),
)
check('增量模式缺少基准禁止提交', !baseMissingState.canSubmit)
const fullEmptyState = evaluateIncrementalState(
  incrementalInput({
    submitMode: 'full',
    spec: { ...spec, pure_manual: true },
    base: null,
    offlineFiles: {},
  }),
)
check(
  '全新纯人工提交只需报告与源码',
  !fullEmptyState.canSubmit &&
    JSON.stringify(fullEmptyState.missingItems) === JSON.stringify(['实验报告 PDF', '源码包']),
)
const fullReadyState = evaluateIncrementalState(
  incrementalInput({
    submitMode: 'full',
    base: null,
    report: { name: '报告.pdf', size: 1024 },
    code: { name: 'code.zip', size: 1024 },
    watermark: { name: 'wm.txt', size: 16 },
    offlineFiles: { tables_summary: { name: 'tables_summary.csv', size: 1024 } },
  }),
)
check('全新提交齐备后允许提交', fullReadyState.canSubmit && fullReadyState.missingItems.length === 0)
const pureManualState = evaluateIncrementalState(
  incrementalInput({
    spec: { ...spec, pure_manual: true, requires_watermark: true, offline_slots: [] },
    base: { ...offlineBase, has_watermark: false },
    report: { name: 'v2.pdf', size: 1024 },
  }),
)
check(
  '纯人工增量只统计报告且不要求水印与 CSV',
  pureManualState.canSubmit && !pureManualState.evalChanged &&
    JSON.stringify(pureManualState.changedFields) === JSON.stringify(['report']) &&
    pureManualState.missingItems.length === 0,
)
const missingWatermarkState = evaluateIncrementalState(
  incrementalInput({
    base: { ...offlineBase, has_watermark: false },
    report: { name: 'v2.pdf', size: 1024 },
  }),
)
check(
  '规则新增必传水印且基准缺失时提示补交',
  missingWatermarkState.missingItems.includes('水印文本') && !missingWatermarkState.canSubmit,
)
check(
  '缺项与在途提示模式变化标记',
  evaluateIncrementalState(
    incrementalInput({
      base: { ...offlineBase, used_eval_mode: 'OFFLINE' },
      spec: { ...spec, eval_mode: 'ONLINE' },
      evalMode: 'ONLINE',
      chDatabase: 'di_lab',
      chUsername: 'reader',
    }),
  ).modeForcedChanged,
)

console.log('改动字段文案与批阅后更新徽章')
check('空改动显示全新提交', formatChangedFields([]) === '全新提交')
check('报告与 CSV 槽位文案', formatChangedFields(['report', 'csv:orders']) === '报告、CSV（orders）')
check(
  '全部改动类型文案齐全',
  formatChangedFields(['code', 'mode', 'watermark', 'ch_auth']) ===
    '源码、评测模式、水印、ClickHouse 凭据',
)
console.log('增量提交摘要（纯人工与自动评测）')
const pureBase = { ...offlineBase, id: 5, auto_score: 0, reviewed_at: null }
const pureSummary = incrementalSummaryText({
  base: pureBase,
  changedFields: ['report'],
  evalChanged: false,
  pureManual: true,
})
check(
  '纯人工增量摘要仅说明人工批阅',
  pureSummary.includes('提交后由助教人工批阅') &&
    !pureSummary.includes('开始测试') &&
    !pureSummary.includes('重测') &&
    !pureSummary.includes('客观分') &&
    !pureSummary.includes('跑出更高'),
)
const pureReviewedSummary = incrementalSummaryText({
  base: { ...pureBase, reviewed_at: '2026-01-01T00:00:00Z' },
  changedFields: ['report'],
  evalChanged: false,
  pureManual: true,
})
check(
  '纯人工已批阅仅追加版本保护说明',
  pureReviewedSummary.includes('提交后由助教人工批阅') &&
    pureReviewedSummary.includes('原版本已批阅，不会替换已批阅正式版与主观分') &&
    !pureReviewedSummary.includes('开始测试') &&
    !pureReviewedSummary.includes('重测') &&
    !pureReviewedSummary.includes('客观分') &&
    !pureReviewedSummary.includes('跑出更高'),
)
const autoReviewedBase = {
  ...offlineBase,
  id: 6,
  auto_score: 28,
  test_status: 'PASSED',
  reviewed_at: '2026-01-01T00:00:00Z',
}
const autoReviewedSummary = incrementalSummaryText({
  base: autoReviewedBase,
  changedFields: ['report'],
  evalChanged: false,
  pureManual: false,
})
check(
  '自动评测已批阅保留沿用与最高客观分提示',
  autoReviewedSummary.includes('可沿用原客观分（28 分）') &&
    autoReviewedSummary.includes('若新版本跑出更高客观分，最终总评会自动按最高客观分重算'),
)
const autoRetestSummary = incrementalSummaryText({
  base: autoReviewedBase,
  changedFields: ['mode'],
  evalChanged: true,
  pureManual: false,
})
check(
  '自动评测材料或模式变化提示开始测试',
  autoRetestSummary.includes('提交后请在「我的提交」点击「开始测试」') &&
    !autoRetestSummary.includes('可沿用原客观分'),
)
const badgeReport = postReviewBadgeView('REPORT')
const badgeCode = postReviewBadgeView('CODE')
const badgeEval = postReviewBadgeView('EVAL_ONLY')
check('有新报告为警告徽章', badgeReport?.label === '有新报告' && badgeReport?.type === 'warning')
check('有新源码为信息徽章', badgeCode?.label === '有新源码' && badgeCode?.type === 'info')
check('仅更新评测材料为静默文字', badgeEval?.label === '仅更新评测材料' && badgeEval?.type === 'muted')
check('无批阅后更新不展示徽章', postReviewBadgeView('NONE') === null)

console.log('免重测继承客观分来源文案（全部有效分分支）')
check(
  '带括号说明追加间隔符来源',
  withInheritedSource('历史有效成绩（重测中）', 8) === '历史有效成绩（重测中） · 沿用自 #8',
)
check('无括号说明追加括号来源', withInheritedSource('最新评测', 8) === '最新评测（沿用自 #8）')
check('无来源时文案不变', withInheritedSource('最新评测', null) === '最新评测')
check(
  'review 模块来源追加函数一致',
  withReviewInheritedSource('有效评测 0 分', 8) === '有效评测 0 分（沿用自 #8）',
)
const inheritedParityCases = [
  ['最新评测', 8],
  ['历史有效成绩（重测中）', 8],
  ['有效评测 0 分', 8],
  ['最新评测', null],
  ['最新评测', undefined],
]
check(
  '评测与批阅模块继承来源格式化一致',
  inheritedParityCases.every(
    ([note, sourceId]) =>
      withInheritedSource(note, sourceId) === withReviewInheritedSource(note, sourceId),
  ),
)
check(
  '重测中展示继承来源',
  scoreView({ ...retesting, score_inherited_from_id: 8 }).note ===
    '历史有效成绩（重测中） · 沿用自 #8',
)
check(
  '系统异常保留有效分展示继承来源',
  scoreView({ ...failedRetest, score_inherited_from_id: 8 }).note ===
    '历史有效成绩（最新重测系统异常） · 沿用自 #8',
)
check(
  '已批阅记录展示继承来源',
  scoreView({ ...reviewed, score_inherited_from_id: 8 }).note ===
    '最近一次评测（批阅时 28） · 沿用自 #8',
)
check(
  '有效零分展示继承来源',
  scoreView({ ...zero, score_inherited_from_id: 8 }).note === '有效零分（沿用自 #8）',
)
check(
  '正常有效分展示继承来源',
  scoreView({ ...latest, score_inherited_from_id: 8 }).note === '最新评测（沿用自 #8）',
)
check(
  '未评测分支不追加继承来源',
  scoreView({ ...unreviewed, score_inherited_from_id: 8 }).note === '未评测',
)
check(
  '批阅页正常有效分展示继承来源',
  reviewScoreView(reviewRecord({ score_inherited_from_id: 8 }), false).objectiveNote ===
    '最近一次有效评测（第 2 轮） · 沿用自 #8',
)
check(
  '批阅页有效零分展示继承来源',
  reviewScoreView(reviewRecord({ auto_score: 0, score_inherited_from_id: 8 }), false).objectiveNote ===
    '有效评测 0 分（沿用自 #8）',
)
check(
  '批阅页重测中展示继承来源',
  reviewScoreView(
    reviewRecord({ test_status: 'TESTING', valid_run_seq: 1, auto_score: 28, score_inherited_from_id: 8 }),
    false,
  ).objectiveNote === '评测进行中，展示第 1 轮评测的有效得分（沿用自 #8）',
)
check(
  '批阅页系统异常展示继承来源',
  reviewScoreView(
    reviewRecord({ test_status: 'SYSTEM_ERROR', valid_run_seq: 1, auto_score: 28, score_inherited_from_id: 8 }),
    false,
  ).objectiveNote === '最新重测系统异常，按第 1 轮评测的有效得分批阅（沿用自 #8）',
)
check(
  '批阅页无有效成绩的系统异常不追加继承来源',
  reviewScoreView(
    reviewRecord({ test_status: 'SYSTEM_ERROR', valid_run_seq: null, auto_score: 0, score_inherited_from_id: 8 }),
    false,
  ).objectiveNote === '系统异常，暂无有效成绩',
)

if (failures > 0) {
  console.error(`\n${failures} 项校验失败`)
  process.exit(1)
}
console.log('\n全部前端校验通过')
