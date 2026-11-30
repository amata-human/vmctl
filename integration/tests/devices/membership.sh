#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
# Sourced by validate.sh; uses its receiver lifecycle and guest preparation.

exercise_membership() {
  prepare_guest "$LOCAL_STATE" membership-host
  prepare_guest "$LOCAL_STATE" membership-dpu 2
  local round sender receiver
  local machines=(membership-host membership-dpu membership-dpu)
  local indexes=(0 0 1)
  local counts=(1 2 2)
  for sender in 0 1 2; do
    vm_for "$LOCAL_STATE" shell "${machines[$sender]}" -- sudo bash /tmp/doorbell-guest.sh wait-two "${indexes[$sender]}" "${counts[$sender]}"
  done
  for round in 1 2; do
    echo "Three-port broadcast round $round"
    for sender in 0 1 2; do
      for receiver in 0 1 2; do
        if [[ $receiver != "$sender" ]]; then
          start_receiver "$LOCAL_STATE" "${machines[$receiver]}" "${indexes[$receiver]}" "${counts[$receiver]}"
        fi
      done
      vm_for "$LOCAL_STATE" shell "${machines[$sender]}" -- sudo bash /tmp/doorbell-guest.sh send-two "${indexes[$sender]}" "${counts[$sender]}"
      finish_receivers
      vm_for "$LOCAL_STATE" shell "${machines[$sender]}" -- sudo bash /tmp/doorbell-guest.sh quiet "${indexes[$sender]}" "${counts[$sender]}"
    done
  done
}
