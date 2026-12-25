import { price } from './price';

export function tax(units: number) {
  return price(units) * 0.1;
}
