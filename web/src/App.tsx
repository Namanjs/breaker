import { useCallback, useEffect, useRef, useState } from 'react'
import { post, type ApplyResult, type DraftResponse, type ExperimentVariantName } from './api'
import { ExperimentsMode } from './ExperimentsMode'
import { Header, type ConsoleMode } from './Header'
import { ActionFeedback, InspectMode, type Feedback, type Incident, type Pending } from './InspectMode'
import { LiveCircuitMode, type BatchAction } from './LiveCircuitMode'
import { useConsole } from './useConsole'

export function App() {
  const [mode, setMode] = useState<ConsoleMode>('inspect')
  const [prompt, setPrompt] = useState('')
  const [incident, setIncident] = useState<Incident | null>(null)
  const [draft, setDraft] = useState<DraftResponse | null>(null)
  const [pending, setPending] = useState<Pending>(null)
  const [feedback, setFeedback] = useState<Feedback | null>(null)

  const inputRef = useRef<HTMLTextAreaElement>(null)
  const inFlight = useRef(false)
  const resetEpoch = useRef(0)

  useEffect(() => {
    if (!feedback || feedback.tone === 'red') return
    const timer = setTimeout(() => {
      setFeedback(current => (current === feedback ? null : current))
    }, 6000)
    return () => clearTimeout(timer)
  }, [feedback])

  const dismissFeedback = useCallback(() => setFeedback(null), [])

  const clearDraft = useCallback(() => {
    setDraft(null)
    setFeedback(null)
  }, [])

  const onReset = useCallback(() => {
    resetEpoch.current++
    setIncident(null)
    setDraft(null)
    setFeedback(previous => (previous?.action === 'reset' ? previous : null))
  }, [])

  const {
    environment,
    traces,
    deployments,
    batch,
    experiments,
    experimentStatus,
    connected,
    sync,
    toolsPulse,
    latestCall,
    lastRun,
    lastVisibilityChange,
    refresh,
  } = useConsole(onReset)

  const busy = pending !== null

  async function act(kind: NonNullable<Pending>, action: () => Promise<void>) {
    if (inFlight.current) return
    inFlight.current = true
    setPending(kind)
    setFeedback(null)
    try {
      await action()
    } catch (cause) {
      setFeedback({ action: kind, message: (cause as Error).message, tone: 'red' })
    } finally {
      inFlight.current = false
      setPending(null)
    }
  }

  function editPrompt(value: string) {
    setPrompt(value)
    clearDraft()
  }

  function attach(call: Incident) {
    setIncident(call)
    const suggested =
      call.toolName === 'modify_infra'
        ? 'Block prod modify_infra changes'
        : 'Cap standard account transfers at $50, keep VIP accounts at $250'
    editPrompt(suggested)
    inputRef.current?.focus()
  }

  function draftRule() {
    void act('draft', async () => {
      const epoch = resetEpoch.current
      const result = await post<DraftResponse>('/assistant/draft', {
        prompt: prompt.trim(),
        incident_call_id: incident?.id,
      })
      if (epoch !== resetEpoch.current) return
      setDraft(result)
      if (result.auto_applied) {
        void environment.refresh()
        void deployments.refresh()
      }
    })
  }

  function applyRule() {
    if (!draft) return
    void act('apply', async () => {
      const result = await post<{
        apply_result: { synced: boolean }
        dry_run: { summary_line: string }
      }>('/policies/apply', {
        prompt: prompt.trim(),
        ...draft.proposal,
      })
      setDraft(null)
      setIncident(null)
      setFeedback({
        action: 'apply',
        tone: result.apply_result.synced ? 'green' : 'amber',
        message: result.apply_result.synced
          ? `Applied to Flagsmith (${result.dry_run.summary_line}).`
          : 'Applied. Awaiting Flagsmith Edge sync.',
      })
      void environment.refresh()
      void deployments.refresh()
      void traces.refresh()
    })
  }

  function revertDeployment(id: number, clearCurrentDraft = false) {
    void act('revert', async () => {
      const result = await post<{ revert_result: { synced: boolean } }>(`/policies/${id}/revert`)
      if (clearCurrentDraft) {
        setDraft(null)
      }
      setFeedback({
        action: 'revert',
        tone: result.revert_result.synced ? 'green' : 'amber',
        message: result.revert_result.synced
          ? 'Reverted. Flagsmith Edge synced.'
          : 'Reverted. Awaiting Flagsmith Edge sync.',
      })
      void environment.refresh()
      void deployments.refresh()
      void traces.refresh()
      void experiments.refresh()
    })
  }

  function runExperiment() {
    void act('experiment-run', async () => {
      await post('/experiments/run')
      await Promise.all([environment.refresh(), deployments.refresh(), experiments.refresh()])
    })
  }

  function promoteExperiment(variantName: ExperimentVariantName) {
    void act('experiment-promote', async () => {
      const { apply_result } = await post<{ apply_result: ApplyResult }>('/experiments/promote', {
        variant_name: variantName,
      })
      if (!apply_result.synced) {
        setFeedback({
          action: 'experiment-promote',
          tone: 'amber',
          message: 'Promotion published. Awaiting Flagsmith Edge sync.',
        })
      }
      await Promise.all([environment.refresh(), deployments.refresh(), experiments.refresh()])
    })
  }

  function resetDemo(resetFlagsmith: boolean) {
    void act('reset', async () => {
      await post('/demo/reset', { reset_flagsmith: resetFlagsmith })
      onReset()
      setFeedback({
        action: 'reset',
        tone: 'green',
        message: resetFlagsmith ? 'Traces and Flagsmith reset to baseline.' : 'Traces and history reset.',
      })
      void refresh()
    })
  }

  function controlBatch(action: BatchAction, pace?: number) {
    void act('batch', async () => {
      await post(`/demo/${action}`, pace === undefined ? undefined : { pace_ms: pace })
      await batch.refresh()
      void traces.refresh()
    })
  }

  return (
    <div className="console-shell">
      <Header
        mode={mode}
        onMode={setMode}
        environment={environment.data}
        connected={connected}
        sync={sync}
        batch={batch.data}
        experimentRunning={experimentStatus?.state === 'running'}
        busy={busy}
        refresh={() => {
          void refresh()
        }}
        reset={resetDemo}
      />

      {environment.error && (
        <div className="global-banner is-error" role="alert">
          <span>Flagsmith state error: {environment.error}</span>
        </div>
      )}

      {mode === 'live' && feedback?.action === 'reset' && (
        <div className="global-banner">
          <ActionFeedback feedback={feedback} onDismiss={dismissFeedback} />
        </div>
      )}

      {mode === 'inspect' ? (
        <InspectMode
          environment={environment.data}
          runs={traces.data}
          tracesError={traces.error}
          prompt={prompt}
          inputRef={inputRef}
          incident={incident}
          draft={draft}
          pending={pending}
          feedback={feedback}
          deployments={deployments.data}
          deploymentError={deployments.error}
          onPrompt={editPrompt}
          onAttach={attach}
          onDetach={() => {
            setIncident(null)
            clearDraft()
          }}
          onDraft={draftRule}
          onApply={applyRule}
          onDiscard={clearDraft}
          onRevert={id => revertDeployment(id, false)}
          onRevertAutoApplied={id => revertDeployment(id, true)}
          onDismissFeedback={dismissFeedback}
        />
      ) : mode === 'live' ? (
        <LiveCircuitMode
          environment={environment.data}
          runs={traces.data}
          tracesError={traces.error}
          batch={batch.data}
          batchError={feedback?.action === 'batch' ? feedback.message : batch.error}
          busy={busy}
          syncPulse={sync.pulse}
          toolsPulse={toolsPulse}
          latestCall={latestCall}
          lastRun={lastRun}
          lastVisibilityChange={lastVisibilityChange}
          onBatch={controlBatch}
        />
      ) : (
        <ExperimentsMode
          overview={experiments.data}
          status={experimentStatus}
          error={experiments.error}
          runs={traces.data}
          deployments={deployments.data}
          environment={environment.data}
          busy={busy}
          starting={pending === 'experiment-run'}
          feedback={feedback?.action.startsWith('experiment-') || feedback?.action === 'revert' || feedback?.action === 'reset' ? feedback : null}
          onRun={runExperiment}
          onPromote={promoteExperiment}
          onRevert={revertDeployment}
          onDismissFeedback={dismissFeedback}
        />
      )}
    </div>
  )
}
