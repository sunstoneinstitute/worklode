-- Only the rows as the up migration wrote them: a price somebody filed or
-- corrected for the same model and day stays.
BEGIN;

DELETE FROM model_prices
 WHERE (model, speed, effective_from, currency, input_micros, cache_write_5m_micros,
        cache_write_1h_micros, cache_read_micros, output_micros) IN (VALUES
    ('claude-opus-5-6',   'standard', date '2000-01-01', 'USD', 4000000, 5000000, 8000000, 200000, 20000000),
    ('claude-opus-5-5',   'standard', date '2000-01-01', 'USD', 4000000, 5000000, 8000000, 200000, 20000000),
    ('claude-sonnet-5-6', 'standard', date '2000-01-01', 'USD', 2000000, 2500000, 4000000, 100000, 10000000),
    ('claude-sonnet-5-5', 'standard', date '2000-01-01', 'USD', 2000000, 2500000, 4000000, 100000, 10000000));

COMMIT;
