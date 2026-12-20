'use client'

import {Player, type PlayerRef} from '@remotion/player'
import {DELIBERATION_DURATION_IN_FRAMES, DELIBERATION_FPS, DeliberationComposition, STAGE_FRAMES} from './remotion/deliberation-composition'

export default function TowerPlayer({connect, start}: {connect: (player: PlayerRef | null) => void, start: number}) {
  return <Player ref={connect} className="council-tower__player" component={DeliberationComposition}
    durationInFrames={DELIBERATION_DURATION_IN_FRAMES} fps={DELIBERATION_FPS} compositionWidth={582} compositionHeight={875}
    controls={false} loop initiallyMuted initialFrame={start * STAGE_FRAMES} numberOfSharedAudioTags={0}
    spaceKeyToPlayOrPause={false} clickToPlay={false} doubleClickToFullscreen={false} style={{width:'100%'}}/>
}
