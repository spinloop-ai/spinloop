export class GetSecretValueCommand {
  constructor(input) { this.input = input; this.operation = 'GetSecretValue'; }
}
export class SecretsManagerClient {
  async send(command) { return globalThis.__secretSend(command); }
}
