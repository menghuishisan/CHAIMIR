import type {
  CheckpointResult,
  CodeTraceDef,
  InteractionDescriptor,
  JsonObject,
  JsonValue,
  NarrativeStepDescriptor,
  PatternBinding,
  RuntimeFrame,
  SimMeta,
  SimState,
  TeachingFrame,
} from './protocol.types.generated'

export type * from './protocol.types.generated'

export type PatternMode = PatternBinding['mode']

export interface SimPackage<TState extends SimState = SimState> {
  meta: SimMeta
  initState(params: SimInitParams, seed: number): TState
  reducer(state: TState, event: SimEvent, context: ReducerContext): TState
  interactions: InteractionDef[]
  render(state: TState): TeachingFrame
  narrative: NarrativeStep[]
  codeTrace: CodeTraceDef
  checkpoints: CheckpointDef[]
}

export type SimInitParams = JsonObject

export interface SimEvent {
  type: string
  source: 'tick' | 'user' | 'system'
  atTick: number
  seq: number
  payload: JsonObject
  target?: string
}

export interface ReducerContext {
  seed: number
  tick: number
  seq: number
  random: DeterministicRandom
}

export interface DeterministicRandom {
  next(): number
  int(min: number, max: number): number
  pick<T>(items: readonly T[]): T
}

export interface InteractionDef extends InteractionDescriptor {
  availableWhen?: (state: SimState) => boolean
}

export interface NarrativeStep extends NarrativeStepDescriptor {
  trigger: (state: SimState, event?: SimEvent) => boolean
}

export interface CheckpointDef {
  id: string
  label: string
  evaluate: (state: SimState) => CheckpointResult
}

export interface RuntimeSnapshot extends RuntimeFrame {
  events: SimEvent[]
}

export interface StageConfig {
  stage: number
  title: string
  description?: string
  components: StageComponents
  unlockCondition?: StageUnlockCondition
  paramBindings?: ParamBinding[]
}

export interface StageComponents {
  envs?: string[]
  sims?: string[]
}

export interface StageUnlockCondition {
  type: 'checkpoint' | 'manual'
  checkpointId?: string
  minScore?: number
}

export interface ParamBinding {
  targetComponent: string
  targetParam: string
  sourceType: 'checkpoint' | 'constant'
  sourceRef?: string
  sourcePath?: string
  constantValue?: JsonValue
}

export interface StageInjectedParam {
  _source: string
  _value: JsonValue
}
