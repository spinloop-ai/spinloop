export class GetObjectCommand {
  constructor(input) { this.input = input; this.operation = 'GetObject'; }
}
export class HeadObjectCommand {
  constructor(input) { this.input = input; this.operation = 'HeadObject'; }
}
export class PutObjectCommand {
  constructor(input) { this.input = input; this.operation = 'PutObject'; }
}
export class S3Client {
  async send(command) { return globalThis.__s3Send(command); }
}
