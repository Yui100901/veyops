declare module 'tar-stream' {
  import { Readable } from 'node:stream';
  interface Header {
    name: string;
    size: number;
    mode?: number;
    mtime?: Date;
    linkname?: string;
    type?: string;
  }
  interface TarPack extends Readable {
    entry(header: Header, body: Buffer): unknown;
    entry(header: Header): NodeJS.WritableStream;
    finalize(): void;
  }
  interface TarExtract extends NodeJS.WritableStream {
    on(event: 'entry', listener: (header: Header, entry: Readable, next: () => void) => void): this;
    destroy(error?: Error): void;
  }
  export function pack(): TarPack;
  export function extract(): TarExtract;
}
