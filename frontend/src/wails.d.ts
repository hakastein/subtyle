import type { FolderScanResult, SubtitleFile, SubtitleStyle, SubtitleEvent, FrameResult, ProjectState, CrashInfo } from './services/types'

declare global {
  interface Window {
    go: {
      main: {
        App: {
          GetLocale(): Promise<string>
          OpenFolder(): Promise<string>
          ScanFolder(dir: string): Promise<FolderScanResult>
          ParseFile(path: string): Promise<SubtitleFile>
          ExtractTrack(videoPath: string, trackIndex: number, trackTitle: string): Promise<SubtitleFile>
          EnsureFullTrack(fileId: string, videoPath: string): Promise<SubtitleEvent[]>
          GeneratePreviewFrame(fileId: string, videoPath: string, styles: SubtitleStyle[], atMs: number): Promise<FrameResult>
          SaveFile(req: { fileId: string; videoPath: string; styles: SubtitleStyle[] }): Promise<string>
          SaveAll(requests: Array<{ fileId: string; videoPath: string; styles: SubtitleStyle[] }>): Promise<string[]>
          CheckAutosave(): Promise<ProjectState | null>
          RestoreProject(): Promise<ProjectState>
          Autosave(state: ProjectState): Promise<void>
          DeleteAutosave(): Promise<void>
          GetVideoDuration(videoPath: string): Promise<number>
          IsFfmpegReady(): Promise<boolean>
          GetFfmpegState(): Promise<{ status: string; progress: number; error: string }>
          GetFfmpegDiag(): Promise<{
            path: string
            version: string
            hasSubtitlesFilter: boolean
            hasLibass: boolean
            filters: string
          }>
          GetLastCrash(): Promise<CrashInfo | null>
          AckCrash(): Promise<void>
        }
      }
    }
    runtime: {
      EventsOn(eventName: string, callback: (...args: unknown[]) => void): void
      EventsEmit(eventName: string, ...args: unknown[]): void
    }
  }
}

export {}
