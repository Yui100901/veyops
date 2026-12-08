import { Injectable } from '@nestjs/common';
import { TaskHandler } from './tasks.types';

@Injectable()
export class TaskHandlerRegistry {
  private readonly handlers = new Map<string, TaskHandler>();
  private graphPump?: (taskId?: string) => Promise<void>;
  private graphTriggerPump?: (signal: AbortSignal) => Promise<void>;
  registerGraphTriggerPump(pump: (signal: AbortSignal) => Promise<void>): void {
    this.graphTriggerPump = pump;
  }
  tickGraphTriggers(signal: AbortSignal): Promise<void> | undefined {
    return this.graphTriggerPump?.(signal);
  }
  registerGraphPump(pump: (taskId?: string) => Promise<void>): void {
    this.graphPump = pump;
  }
  advanceGraphRuns(taskId?: string): Promise<void> | undefined {
    return this.graphPump?.(taskId);
  }
  register(handler: TaskHandler): void {
    if (this.handlers.has(handler.type))
      throw new Error(`Task handler already registered: ${handler.type}`);
    this.handlers.set(handler.type, handler);
  }
  get(type: string): TaskHandler {
    const handler = this.handlers.get(type);
    if (!handler) throw new Error(`Unsupported task type: ${type}`);
    return handler;
  }
}
