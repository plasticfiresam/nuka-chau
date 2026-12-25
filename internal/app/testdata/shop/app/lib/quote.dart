class Quote {
  final int total;

  const Quote(this.total);

  factory Quote.fromJson(Map<String, Object?> data) => Quote(data['total'] as int);
}
