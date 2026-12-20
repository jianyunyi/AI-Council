'use client'

import dynamic from 'next/dynamic'
import {useEffect, useState} from 'react'
import type {PlayerRef} from '@remotion/player'
import {FileStack, Fingerprint, MessagesSquare, Pause, Play, Scale, SquareTerminal} from 'lucide-react'
import {DELIBERATION_FPS, DELIBERATION_STAGES, FloorSignal, getActiveStageIndex, STAGE_FRAMES} from './remotion/deliberation-composition'

const TowerPlayer = dynamic(() => import('./tower-player'), {ssr:false})

const stages = [
  {icon: FileStack, summary: '各模型分别给出方案'},
  {icon: MessagesSquare, summary: '交叉审查，找出盲点'},
  {icon: Scale, summary: '权衡证据，形成计划'},
  {icon: Fingerprint, summary: '由你核对变更和命令'},
  {icon: SquareTerminal, summary: '执行计划并验证结果'},
]

export function CouncilTower() {
  const [motion, setMotion] = useState(false)
  const [player, setPlayer] = useState<PlayerRef | null>(null)
  const [playing, setPlaying] = useState(false)
  const [active, setActive] = useState(0)
  const [fallback, setFallback] = useState(false)

  useEffect(() => {
    const preference = window.matchMedia?.('(prefers-reduced-motion: reduce)')
    function update() {
      setMotion(!preference?.matches)
      if (preference?.matches) setPlaying(false)
    }
    update()
    preference?.addEventListener('change', update)
    return () => preference?.removeEventListener('change', update)
  }, [])

  useEffect(() => {
    if (!player) return
    const sync = () => setActive(getActiveStageIndex(player.getCurrentFrame(), DELIBERATION_FPS))
    player.addEventListener('frameupdate', sync)
    return () => player.removeEventListener('frameupdate', sync)
  }, [player])

  function select(index: number) {
    player?.pause()
    player?.seekTo(index * STAGE_FRAMES + 15)
    setActive(index)
    setPlaying(false)
  }

  return <>
    <section className="council-tower" aria-label="协商钟塔演示">
      <aside className="council-tower__evidence sr-only">
        <ol>{DELIBERATION_STAGES.map(stage => <li key={stage}>{stage}</li>)}</ol>
        <p>人工批准是执行的前提</p>
      </aside>
      <div className="tower-window" aria-hidden="true">
        <picture>
          {!fallback && <source srcSet="/council-tower-scene.png"/>}
          <img alt="" className={'council-tower__plate' + (fallback ? ' is-fallback' : '')}
            src="/council-tower-plate.png" onError={() => setFallback(true)}/>
        </picture>
        {motion && <div className="tower-animation">
          <TowerPlayer connect={setPlayer} start={active}/>
        </div>}
        <div className="council-tower__fallback">{motion && !player && <FloorSignal stage={active}/>}</div>
        {!motion && <FloorSignal stage={active}/>}
      </div>
    </section>
    <section className="stages" aria-labelledby="stage-title">
      <header>
        <h2 id="stage-title">协商流程</h2>
        {player && <button className="play-demo" aria-label={playing ? '暂停演示' : '播放演示'} onClick={() => {
          player.toggle()
          setPlaying(player.isPlaying())
        }}>{playing ? <Pause/> : <Play/>}{playing ? '暂停' : '演示'}</button>}
      </header>
      <ol className="tower-hero__rail" aria-label="协商阶段">
        {DELIBERATION_STAGES.map((stage, index) => {
          const {icon: Icon, summary} = stages[index]
          return <li key={stage}>
            <button aria-pressed={index === active} onClick={() => select(index)}>
              <span className="stage-icon"><Icon aria-hidden="true"/></span>
              <span className="stage-copy"><strong>{stage}</strong><small>{summary}</small></span>
              <span className="stage-number" aria-hidden="true">0{index + 1}</span>
            </button>
          </li>
        })}
      </ol>
      <p className="demo-note">图中模型仅作示例</p>
    </section>
  </>
}
