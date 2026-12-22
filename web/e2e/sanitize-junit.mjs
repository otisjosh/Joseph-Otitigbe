import { existsSync, readFileSync, writeFileSync } from 'node:fs';

const [file, keyFile] = process.argv.slice(2);
if (!file || !existsSync(file)) {
  process.exit(0);
}

let text = readFileSync(file, 'utf8');
if (keyFile && existsSync(keyFile)) {
  const adminKey = readFileSync(keyFile, 'utf8').trim();
  if (adminKey) {
    text = text.split(adminKey).join('[REDACTED_ADMIN_KEY]');
  }
}

text = text
  .replace(/Bearer\s+[^\s<"']+/gi, 'Bearer [REDACTED]')
  .replace(/Authorization[^\n<]*/gi, 'Authorization: [REDACTED]')
  .replace(/atlas_[A-Za-z0-9._-]+/g, '[REDACTED_API_KEY]')
  .replace(/e2e-[A-Za-z0-9-]+@example\.test/g, '[REDACTED_TEST_EMAIL]')
  .replace(/e2e-[A-Za-z0-9-]+/g, '[REDACTED_TEST_DATA]')
  .replace(/[A-Za-z0-9_-]{43}/g, '[REDACTED_SECRET]');

writeFileSync(file, text);
