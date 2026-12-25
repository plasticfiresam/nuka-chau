import 'quote.dart';

String priceLabel(Map<String, Object?> response) {
  final quote = Quote.fromJson(response);
  return (quote.total / 100).toStringAsFixed(2);
}
