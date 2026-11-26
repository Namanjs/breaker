import { useCallback, useEffect, useRef, useState } from 'react'
import {
  request,
  type AgentRun,
  type BatchStatus,
  type EnvironmentSummary,
  type PolicyDeployment,
  type RunWithCalls,
  type StreamEvent,
  type ToolCall,
  type ToolVisibilityChange,
} from './api'

function useResource<T>(path: string) {
  const [data, setData] = useState<T>()
  const [error, setError] = useState('')
  const activeRequest = useRef<AbortController>(null)

  const refresh = useCallback(async () => {
    activeRequest.current?.abort()
    const controller = new AbortController()
    activeRequest.current = controller
    try {
      const result = await request<T>(path, { signal: controller.signal })
      if (!controller.signal.aborted) {
        setData(result)
        setError('')
      }
    } catch (cause) {
      if (!controller.signal.aborted) setError((cause as Error).message)
    }
  }, [path])

  const receive = useCallback((value: T) => {
    activeRequest.current?.abort()
    setData(value)
    setError('')
  }, [])

  useEffect(() => () => activeRequest.current?.abort(), [])
  return { data, error, refresh, receive }
}

export function useConsole(onReset: () => void) {
  const environment = useResource<EnvironmentSummary>('/flagsmith/state')
  const traces = useResource<RunWithCalls[]>('/traces')
  const deployments = useResource<PolicyDeployment[]>('/deployments')
  const batch = useResource<BatchStatus>('/demo/status')
  const { refresh: refreshEnvironment } = environment
  const { refresh: refreshTraces } = traces
  const { refresh: refreshDeployments } = deployments
  const { refresh: refreshBatch, receive: receiveBatch } = batch

  const [connected, setConnected] = useState(false)
  const [sync, setSync] = useState({ timestamp: '', pulse: false })
  const [toolsPulse, setToolsPulse] = useState(false)
  const [latestCall, setLatestCall] = useState<ToolCall | null>(null)
  const [lastRun, setLastRun] = useState<AgentRun | null>(null)
  const [lastVisibilityChange, setLastVisibilityChange] = useState<{
    changes: ToolVisibilityChange[]
    pulse: boolean
  } | null>(null)

  const refresh = useCallback(() => Promise.all([
    refreshEnvironment(),
    refreshTraces(),
    refreshDeployments(),
    refreshBatch(),
  ]), [refreshEnvironment, refreshTraces, refreshDeployments, refreshBatch])

  useEffect(() => {
    void refresh()
    const stream = new EventSource('/api/events')
    let syncTimer: ReturnType<typeof setTimeout>
    let toolsTimer: ReturnType<typeof setTimeout>
    let visibilityTimer: ReturnType<typeof setTimeout>
    let wasConnected = false
    let previousTools: string[] = []

    stream.onopen = () => {
      setConnected(true)
      if (wasConnected) setSync({ timestamp: '', pulse: false })
      wasConnected = true
      void refresh()
    }
    stream.onerror = () => setConnected(false)

    function highlightTools() {
      setToolsPulse(true)
      clearTimeout(toolsTimer)
      toolsTimer = setTimeout(() => setToolsPulse(false), 1400)
    }

    function receive(event: Event) {
      const payload = JSON.parse((event as MessageEvent<string>).data) as StreamEvent
      switch (event.type) {
        case 'flagsmith_sync':
        case 'tools_list_changed':
          setSync(last => ({ timestamp: payload.updated_at || last.timestamp, pulse: true }))
          clearTimeout(syncTimer)
          syncTimer = setTimeout(() => setSync(last => ({ ...last, pulse: false })), 1300)

          if (payload.visibility_changes?.length) {
            setLastVisibilityChange({ changes: payload.visibility_changes, pulse: true })
            clearTimeout(visibilityTimer)
            visibilityTimer = setTimeout(() => {
              setLastVisibilityChange(last => last ? { ...last, pulse: false } : null)
            }, 1800)
            if (payload.visibility_changes.some(change => !change.enabled)) {
              highlightTools()
            }
          }
          void refreshEnvironment()
          break

        case 'tool_call':
          if (payload.tool_call) {
            setLatestCall(payload.tool_call)
          }
          void refreshTraces()
          break

        case 'run_update':
          if (payload.run) {
            setLastRun(payload.run)
          }
          void refreshTraces()
          break

        case 'batch_status':
        case 'runner_tools_updated': {
          if (!payload.batch_status) break
          const tools = payload.batch_status.active_tools ?? []
          const toolRemoved = previousTools.some(tool => !tools.includes(tool))
          if (event.type === 'runner_tools_updated' || toolRemoved) {
            highlightTools()
          }
          previousTools = tools
          receiveBatch(payload.batch_status)
          break
        }

        case 'policy_applied':
        case 'policy_reverted':
          void refreshDeployments()
          void refreshEnvironment()
          void refreshTraces()
          break

        case 'demo_reset':
          setLatestCall(null)
          setLastRun(null)
          setLastVisibilityChange(null)
          onReset()
          void refresh()
          break
      }
    }

    for (const type of [
      'flagsmith_sync',
      'tools_list_changed',
      'tool_call',
      'run_update',
      'batch_status',
      'runner_tools_updated',
      'policy_applied',
      'policy_reverted',
      'demo_reset',
    ]) {
      stream.addEventListener(type, receive)
    }

    return () => {
      stream.close()
      clearTimeout(syncTimer)
      clearTimeout(toolsTimer)
      clearTimeout(visibilityTimer)
    }
  }, [onReset, receiveBatch, refresh, refreshDeployments, refreshEnvironment, refreshTraces])

  return {
    environment,
    traces,
    deployments,
    batch,
    connected,
    sync,
    toolsPulse,
    latestCall,
    lastRun,
    lastVisibilityChange,
    refresh,
  }
}
