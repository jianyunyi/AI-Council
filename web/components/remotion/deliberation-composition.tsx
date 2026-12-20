import {interpolate, useCurrentFrame, useVideoConfig} from 'remotion'

export const DELIBERATION_STAGES = ['独立提案', '匿名互审', '裁判决策', '人工批准', '受控执行'] as const
export const DELIBERATION_FPS = 30
export const STAGE_FRAMES = 2 * DELIBERATION_FPS
export const DELIBERATION_DURATION_IN_FRAMES = STAGE_FRAMES * DELIBERATION_STAGES.length

export function getActiveStageIndex(frame: number, fps: number) {
  return Math.floor(frame / (2 * fps)) % DELIBERATION_STAGES.length
}

// Floor positions in the central architectural illustration, from the lobby up.
const floors = [803, 692, 582, 247, 144]

export function FloorSignal({stage, progress = 1}: {stage: number, progress?: number}) {
  const height = interpolate(progress, [0, 0.22], [floors[stage - 1] ?? floors[0], floors[stage]], {extrapolateRight: 'clamp'})
  return <div className="floor-signal" style={{top: (height / 875) * 100 + '%'}}>
    <span>0{stage + 1}</span>
  </div>
}

export function DeliberationComposition() {
  const frame = useCurrentFrame()
  const {fps} = useVideoConfig()
  return <FloorSignal stage={getActiveStageIndex(frame, fps)} progress={frame % STAGE_FRAMES / STAGE_FRAMES}/>
}
