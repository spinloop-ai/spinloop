class Schema {
  constructor(check) {
    this.check = check;
    this.isOptional = false;
    this.validators = [];
  }
  optional() { this.isOptional = true; return this; }
  passthrough() { return this; }
  min(length) {
    this.validators.push((value) => typeof value === 'string' && value.length >= length ? null : 'Too short');
    return this;
  }
  int() {
    this.validators.push((value) => Number.isInteger(value) ? null : 'Expected integer');
    return this;
  }
  positive() {
    this.validators.push((value) => value > 0 ? null : 'Expected positive number');
    return this;
  }
  refine(predicate) {
    this.validators.push((value) => predicate(value) ? null : 'Invalid value');
    return this;
  }
  validate(value, path) {
    if (value === undefined) return this.isOptional ? [] : [{ path, message: 'Required' }];
    const issues = this.check(value, path);
    for (const validator of this.validators) {
      const message = validator(value);
      if (message) issues.push({ path, message });
    }
    return issues;
  }
  safeParse(value) {
    const issues = this.validate(value, []);
    return issues.length ? { success: false, error: { issues } } : { success: true, data: value };
  }
}

const string = () => new Schema((value, path) => typeof value === 'string' ? [] : [{ path, message: 'Expected string' }]);
const number = () => new Schema((value, path) => typeof value === 'number' && !Number.isNaN(value) ? [] : [{ path, message: 'Expected number' }]);
const literal = (expected) => new Schema((value, path) => value === expected ? [] : [{ path, message: 'Invalid literal' }]);
const array = (schema) => new Schema((value, path) => {
  if (!Array.isArray(value)) return [{ path, message: 'Expected array' }];
  return value.flatMap((item, index) => schema.validate(item, [...path, index]));
});
const object = (shape) => new Schema((value, path) => {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return [{ path, message: 'Expected object' }];
  return Object.entries(shape).flatMap(([key, schema]) => schema.validate(value[key], [...path, key]));
});

export const z = { string, number, literal, array, object };
