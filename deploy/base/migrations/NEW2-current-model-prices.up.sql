-- Standard prices of the current models, in micro-units per million tokens. A
-- model without a row has no cost, and an unattended run refuses to use it
-- (WL-SPEC-86). A price somebody already filed for the same model and day stays.
BEGIN;

INSERT INTO model_prices (model, speed, effective_from, currency, input_micros, cache_write_5m_micros,
                          cache_write_1h_micros, cache_read_micros, output_micros) VALUES
    ('claude-opus-5-6',   'standard', '2000-01-01', 'USD', 4000000, 5000000, 8000000, 200000, 20000000),
    ('claude-opus-5-5',   'standard', '2000-01-01', 'USD', 4000000, 5000000, 8000000, 200000, 20000000),
    ('claude-sonnet-5-6', 'standard', '2000-01-01', 'USD', 2000000, 2500000, 4000000, 100000, 10000000),
    ('claude-sonnet-5-5', 'standard', '2000-01-01', 'USD', 2000000, 2500000, 4000000, 100000, 10000000)
ON CONFLICT (model, speed, effective_from) DO NOTHING;

COMMIT;
