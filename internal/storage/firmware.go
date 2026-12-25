package storage

import "context"

// Firmware batches use immutable headers and one replaceable snapshot per device.
func (s *Store) FirmwareRecords(ctx context.Context) ([][]byte, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT payload FROM firmware_tasks ORDER BY device_id, task_id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result [][]byte
	for rows.Next() {
		var b []byte
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		result = append(result, b)
	}
	return result, rows.Err()
}

func (s *Store) SaveFirmware(ctx context.Context, task, device string, payload []byte) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO firmware_tasks(task_id,device_id,payload) VALUES(?,?,?) ON CONFLICT(task_id,device_id) DO UPDATE SET payload=excluded.payload", task, device, payload)
	return err
}
