import { useCallback, useRef, useState } from 'react'
import { Activity, type BatchAction, type Incident } from './Activity'
import { post, type Draft } from './api'
import { Header } from './Header'
import { ActionFeedback, Policy, type Feedback, type Pending } from './Policy'
import { useConsole } from './useConsole'

export function App() {
  const [prompt, setPrompt] = useState('')
  const [incident, setIncident] = useState<Incident | null>(null)
  const [draft, setDraft] = useState<Draft | null>(null)
  const [pending, setPending] = useState<Pending>(null)
  const [feedback, setFeedback] = useState<Feedback | null>(null)
  const input = useRef<HTMLTextAreaElement>(null)
  const inFlight = useRef(false)
  const resetEpoch = useRef(0)
  const clearDraft = useCallback(() => {
    setDraft(null)
    setFeedback(null)
  }, [])
  const onReset = useCallback(() => {
    resetEpoch.current++
    setIncident(null)
    setDraft(null)
    setFeedback(previous => previous?.action === 'reset' ? previous : null)
  }, [])
  const { environment, traces, deployments, batch, connected, sync, toolsPulse, refresh } = useConsole(onReset)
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
    editPrompt('Cap standard customer refunds at $50, keep VIPs at $250')
    input.current?.focus()
  }

  function draftRule() {
    void act('draft', async () => {
      const epoch = resetEpoch.current
      const result = await post<Draft>('/assistant/draft', { prompt: prompt.trim(), incident_call_id: incident?.id })
      if (epoch === resetEpoch.current) setDraft(result)
    })
  }

  function applyRule() {
    if (!draft) return
    void act('apply', async () => {
      const result = await post<{ apply_result: { synced: boolean }; dry_run: { summary_line: string } }>('/policies/apply', {
        prompt: prompt.trim(), ...draft.proposal,
      })
      setDraft(null)
      setIncident(null)
      setFeedback({
        action: 'apply',
        tone: result.apply_result.synced ? 'green' : 'amber',
        message: result.apply_result.synced
          ? `Applied. Flagsmith Edge synced. ${result.dry_run.summary_line}`
          : 'Applied. Awaiting Flagsmith Edge sync.',
      })
      void environment.refresh()
      void deployments.refresh()
    })
  }

  function revert(id: number) {
    void act('revert', async () => {
      const result = await post<{ revert_result: { synced: boolean } }>(`/policies/${id}/revert`)
      setFeedback({
        action: 'revert',
        tone: result.revert_result.synced ? 'green' : 'amber',
        message: result.revert_result.synced ? 'Reverted. Flagsmith Edge synced.' : 'Reverted. Awaiting Flagsmith Edge sync.',
      })
      void environment.refresh()
      void deployments.refresh()
    })
  }

  function reset(resetFlagsmith: boolean) {
    void act('reset', async () => {
      await post('/demo/reset', { reset_flagsmith: resetFlagsmith })
      onReset()
      setFeedback({ action: 'reset', tone: 'green', message: resetFlagsmith ? 'Demo traces and Flagsmith reset.' : 'Demo traces reset.' })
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
    <div className="console">
      <a className="skip-link" href="#activity">Skip to agent activity</a>
      <Header environment={environment.data} error={environment.error} connected={connected} sync={sync}
        batch={batch.data} toolsPulse={toolsPulse} busy={busy} refresh={() => { void refresh() }} reset={reset}
        status={feedback?.action === 'reset' && <ActionFeedback feedback={feedback} />} />
      <main className="workspace">
        <Activity runs={traces.data} error={traces.error} batch={batch.data} batchError={feedback?.action === 'batch' ? feedback.message : batch.error}
          busy={busy} onAttach={attach} onBatch={controlBatch} />
        <Policy prompt={prompt} input={input} incident={incident} draft={draft} pending={pending}
          feedback={feedback} deployments={deployments.data} deploymentError={deployments.error}
          onPrompt={editPrompt} onDetach={() => { setIncident(null); clearDraft() }} onDraft={draftRule}
          onApply={applyRule} onDiscard={clearDraft} onRevert={revert} />
      </main>
    </div>
  )
}
