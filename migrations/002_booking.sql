-- Booking demo schema. These tables belong to the booking app only.
-- PayFlow never reads them, and the booking app never reads PayFlow's tables:
-- the two services talk over HTTP, like real separate services.
-- Prices are integers in paise (450000 = Rs 4500.00).

CREATE TABLE flights (
    id              TEXT PRIMARY KEY,                       -- e.g. PF-101
    origin          TEXT        NOT NULL,
    destination     TEXT        NOT NULL,
    departure_time  TIMESTAMPTZ NOT NULL,
    price           BIGINT      NOT NULL CHECK (price > 0), -- per seat, in paise
    seats_total     INT         NOT NULL CHECK (seats_total > 0),
    seats_available INT         NOT NULL,
    -- the database itself refuses to oversell or to "release" more seats than exist
    CONSTRAINT seats_within_range CHECK (seats_available >= 0 AND seats_available <= seats_total)
);

CREATE TABLE bookings (
    id               TEXT PRIMARY KEY,                      -- e.g. bk_9f2a41c0d3e5
    flight_id        TEXT        NOT NULL REFERENCES flights (id),
    passenger_name   TEXT        NOT NULL,
    passenger_email  TEXT        NOT NULL,
    seats            INT         NOT NULL CHECK (seats BETWEEN 1 AND 9),
    amount           BIGINT      NOT NULL CHECK (amount > 0), -- calculated by the server, in paise
    status           TEXT        NOT NULL CHECK (status IN (
                        'PENDING_PAYMENT', 'CONFIRMED', 'FAILED', 'EXPIRED', 'CANCELLED')),
    payment_id       TEXT,                                  -- PayFlow's payment ID, set when payment starts
    gateway_order_id TEXT,
    pnr              TEXT UNIQUE,                           -- ticket number, set when CONFIRMED
    expires_at       TIMESTAMPTZ NOT NULL,                  -- unpaid bookings expire after this
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_bookings_flight_id ON bookings (flight_id);
-- speeds up "find unpaid bookings that have expired"
CREATE INDEX idx_bookings_status_expires ON bookings (status, expires_at);

-- Seed data: 10 made-up flights ("PF" = PayFlow Air, not a real airline).
INSERT INTO flights (id, origin, destination, departure_time, price, seats_total, seats_available) VALUES
    ('PF-101', 'DEL', 'BOM', '2027-01-15 08:30:00+05:30', 450000, 20, 20),
    ('PF-102', 'BOM', 'DEL', '2027-01-15 18:00:00+05:30', 480000, 20, 20),
    ('PF-201', 'DEL', 'BLR', '2027-01-16 06:45:00+05:30', 550000, 25, 25),
    ('PF-202', 'BLR', 'DEL', '2027-01-16 19:15:00+05:30', 570000, 25, 25),
    ('PF-301', 'DEL', 'HYD', '2027-01-17 09:10:00+05:30', 420000, 15, 15),
    ('PF-302', 'HYD', 'DEL', '2027-01-17 20:00:00+05:30', 430000, 15, 15),
    ('PF-401', 'BOM', 'BLR', '2027-01-18 07:30:00+05:30', 320000, 30, 30),
    ('PF-402', 'BLR', 'BOM', '2027-01-18 21:00:00+05:30', 340000, 30, 30),
    ('PF-501', 'DEL', 'CCU', '2027-01-19 10:00:00+05:30', 510000, 10, 10),
    ('PF-502', 'CCU', 'DEL', '2027-01-19 17:30:00+05:30', 520000, 10, 10);