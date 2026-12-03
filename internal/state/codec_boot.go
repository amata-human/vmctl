// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/bootselection"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func syncMachineBoot(ctx context.Context, r sqlRunner, machine domain.Machine) error {
	if machine.BootSetting == nil {
		if _, err := r.ExecContext(ctx, `DELETE FROM machine_boot_settings WHERE machine_id = ?`, machine.ID); err != nil {
			return err
		}
	} else {
		s := machine.BootSetting
		if err := bootselection.ValidateSetting(*s); err != nil {
			return err
		}
		option, err := encodeOptionalJSON(s.Option)
		if err != nil {
			return err
		}
		if _, err := r.ExecContext(ctx, `INSERT INTO machine_boot_settings (machine_id,selection_id,lifetime,option_json) VALUES (?,?,?,?) ON CONFLICT(machine_id) DO UPDATE SET selection_id=excluded.selection_id,lifetime=excluded.lifetime,option_json=excluded.option_json`, machine.ID, s.ID, s.Lifetime, option); err != nil {
			return err
		}
	}
	if machine.BootIntent == nil {
		_, err := r.ExecContext(ctx, `DELETE FROM machine_boot_intents WHERE machine_id = ?`, machine.ID)
		return err
	}
	i := machine.BootIntent
	if err := domain.ValidateBootOrder(machine.Name, i.DefaultBootOrder); err != nil {
		return err
	}
	order, err := json.Marshal(i.DefaultBootOrder)
	if err != nil {
		return fmt.Errorf("encode accepted default boot order: %w", err)
	}
	if err := bootselection.ValidateSetting(domain.BootSetting{ID: i.ID, Lifetime: i.Lifetime, Option: i.Option}); err != nil {
		return err
	}
	policy, err := acceleration.Parse(string(i.Accelerator))
	if err != nil {
		return stateDecodeError(err)
	}
	var existing int
	if err := r.QueryRowContext(ctx, `SELECT count(*) FROM machine_boot_intents WHERE machine_id=?`, machine.ID).Scan(&existing); err != nil {
		return err
	}
	if existing == 0 {
		if err := rejectStackTeardown(ctx, r, machine.Stack); err != nil {
			return err
		}
	}
	option, err := encodeOptionalJSON(i.Option)
	if err != nil {
		return err
	}
	_, err = r.ExecContext(ctx, `INSERT INTO machine_boot_intents (machine_id,intent_id,power_operation_id,original_generation,selection_id,lifetime,option_json,force,accelerator,obstruction,restore_execution,leave_paused,default_boot_order_json) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(machine_id) DO UPDATE SET intent_id=excluded.intent_id,power_operation_id=excluded.power_operation_id,original_generation=excluded.original_generation,selection_id=excluded.selection_id,lifetime=excluded.lifetime,option_json=excluded.option_json,force=excluded.force,accelerator=excluded.accelerator,obstruction=excluded.obstruction,restore_execution=excluded.restore_execution,leave_paused=excluded.leave_paused,default_boot_order_json=excluded.default_boot_order_json`, machine.ID, i.ID, nullString(i.PowerOperationID), i.OriginalGeneration, i.SettingID, i.Lifetime, option, boolInt(i.Force), policy, i.Obstruction, i.RestoreExecution, boolInt(i.LeavePaused), string(order))
	if err != nil {
		return err
	}
	if i.PowerOperationID != "" {
		_, err = r.ExecContext(ctx, `UPDATE power_operations SET phase='restart_reserved' WHERE id=? AND status IN ('accepted','running') AND phase IN ('accepted','executing')`, i.PowerOperationID)
	}
	return err
}

func hydrateMachineBoot(ctx context.Context, r sqlRunner, machine *domain.Machine) error {
	var setting domain.BootSetting
	var option sql.NullString
	err := r.QueryRowContext(ctx, `SELECT selection_id,lifetime,option_json FROM machine_boot_settings WHERE machine_id=?`, machine.ID).Scan(&setting.ID, &setting.Lifetime, &option)
	if err == nil {
		if err := json.Unmarshal([]byte(option.String), &setting.Option); err != nil {
			return stateDecodeError(err)
		}
		if err := bootselection.ValidateSetting(setting); err != nil {
			return stateDecodeError(err)
		}
		machine.BootSetting = &setting
	} else if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("load boot setting: %w", err)
	}
	var intent domain.BootIntent
	var owner sql.NullString
	var force, leavePaused int
	var policy, order string
	err = r.QueryRowContext(ctx, `SELECT intent_id,power_operation_id,original_generation,selection_id,lifetime,option_json,force,accelerator,obstruction,restore_execution,leave_paused,default_boot_order_json FROM machine_boot_intents WHERE machine_id=?`, machine.ID).Scan(&intent.ID, &owner, &intent.OriginalGeneration, &intent.SettingID, &intent.Lifetime, &option, &force, &policy, &intent.Obstruction, &intent.RestoreExecution, &leavePaused, &order)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load accepted boot intent: %w", err)
	}
	intent.PowerOperationID = owner.String
	intent.Force = force != 0
	intent.LeavePaused = leavePaused != 0
	intent.Accelerator, err = acceleration.Parse(policy)
	if err != nil {
		return stateDecodeError(err)
	}
	if err := json.Unmarshal([]byte(option.String), &intent.Option); err != nil {
		return stateDecodeError(err)
	}
	if err := bootselection.ValidateSetting(domain.BootSetting{ID: intent.ID, Lifetime: intent.Lifetime, Option: intent.Option}); err != nil {
		return stateDecodeError(err)
	}
	if err := json.Unmarshal([]byte(order), &intent.DefaultBootOrder); err != nil {
		return stateDecodeError(fmt.Errorf("decode accepted default boot order: %w", err))
	}
	if err := domain.ValidateBootOrder(machine.Name, intent.DefaultBootOrder); err != nil {
		return stateDecodeError(err)
	}
	machine.BootIntent = &intent
	return nil
}
