const useColor = process.stdout.isTTY && !process.env.NO_COLOR;
const paint = (code: string) => (text: string) => (useColor ? `\u001b[${code}m${text}\u001b[0m` : text);
export const dim = paint('2');
export const bold = paint('1');
export const green = paint('32');
export const yellow = paint('33');
export const red = paint('31');
export const cyan = paint('36');

function stamp(): string {
  const d = new Date();
  return `${d.getHours().toString().padStart(2, '0')}:${d.getMinutes().toString().padStart(2, '0')}:${d.getSeconds().toString().padStart(2, '0')}`;
}

export interface Logger {
  info(message: string): void;
  warn(message: string): void;
  error(message: string): void;
  debug(message: string): void;
}

export function createLogger(prefix = 'devices'): Logger {
  const write = (line: string) => process.stdout.write(`${dim(stamp())} ${dim(prefix)} ${line}\n`);
  return {
    info: (m) => write(m),
    warn: (m) => write(yellow('warn ') + m),
    error: (m) => write(red('error ') + m),
    debug: (m) => { if (process.env.DEVICES_DEBUG) write(dim(m)); },
  };
}
