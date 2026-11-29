<script setup lang="ts">
import { computed, ref } from "vue";
import type { ParamSpec } from "@/api/aegis";
import { resolveLocalizedText } from "@/utils/aegisLabels";

defineOptions({ name: "OperatorParamsForm" });

const props = withDefaults(
  defineProps<{
    schema: ParamSpec[];
    modelValue: Record<string, any>;
    locale?: string;
    disabled?: boolean;
    compact?: boolean;
  }>(),
  {
    schema: () => [],
    modelValue: () => ({}),
    locale: "zh-CN",
    disabled: false,
    compact: false
  }
);

const emit = defineEmits<{
  (e: "update:modelValue", value: Record<string, any>): void;
}>();

const advancedOpen = ref<string[]>([]);

const basicParams = computed(() =>
  (props.schema ?? []).filter(p => (p.group ?? "basic") !== "advanced")
);
const advancedParams = computed(() =>
  (props.schema ?? []).filter(p => p.group === "advanced")
);

function getLabel(spec: ParamSpec): string {
  if (!props.locale.toLowerCase().startsWith("zh") && spec.label_en) {
    return spec.label_en;
  }
  return resolveLocalizedText(spec.label, props.locale) || spec.key;
}

function getDesc(spec: ParamSpec): string {
  if (!props.locale.toLowerCase().startsWith("zh") && spec.description_en) {
    return spec.description_en;
  }
  return resolveLocalizedText(spec.description, props.locale);
}

function getOptionLabel(opt: { value: string | number | boolean; label: Record<string, string> | string; label_en?: string }): string {
  if (!props.locale.toLowerCase().startsWith("zh") && opt.label_en) {
    return opt.label_en;
  }
  return resolveLocalizedText(opt.label, props.locale) || String(opt.value);
}

function getValue(spec: ParamSpec): any {
  const cur = props.modelValue?.[spec.key];
  if (cur !== undefined && cur !== null) return cur;
  if (spec.default !== undefined) return spec.default;
  if (spec.type === "boolean") return false;
  if (spec.type === "multi_select") return [];
  if (spec.type === "number" || spec.type === "integer") return spec.min ?? 0;
  return "";
}

function setValue(spec: ParamSpec, val: any) {
  let typedVal = val;
  if (spec.type === "integer" && typeof val === "number") {
    typedVal = Math.round(val);
  }
  const next: Record<string, any> = {
    ...(props.modelValue ?? {}),
    [spec.key]: typedVal
  };
  emit("update:modelValue", next);
}

function useSlider(spec: ParamSpec): boolean {
  return (
    spec.type === "number" &&
    typeof spec.min === "number" &&
    typeof spec.max === "number" &&
    spec.max - spec.min <= 10
  );
}
</script>

<template>
  <div class="operator-params-form">
    <div
      v-if="!schema || schema.length === 0"
      data-testid="empty-params"
      class="text-xs text-gray-400 py-2"
    >
      {{ locale.startsWith("zh") ? "该算子无可调参数" : "No configurable parameters" }}
    </div>

    <el-form
      v-else
      :label-position="compact ? 'top' : 'left'"
      :label-width="compact ? undefined : '148px'"
      size="small"
    >
      <el-form-item
        v-for="spec in basicParams"
        :key="spec.key"
        :label="getLabel(spec)"
      >
        <div class="w-full">
          <div class="flex items-center gap-2 w-full">
            <!-- number with narrow range: slider + input -->
            <template v-if="useSlider(spec)">
              <el-slider
                :model-value="Number(getValue(spec))"
                :min="spec.min"
                :max="spec.max"
                :step="spec.step ?? 0.05"
                :disabled="disabled"
                class="flex-1"
                @update:model-value="v => setValue(spec, v)"
              />
              <el-input-number
                :model-value="Number(getValue(spec))"
                :min="spec.min"
                :max="spec.max"
                :step="spec.step ?? 0.05"
                :precision="2"
                :disabled="disabled"
                controls-position="right"
                style="width: 100px"
                @update:model-value="v => setValue(spec, v)"
              />
            </template>

            <!-- number or integer -->
            <template v-else-if="spec.type === 'number' || spec.type === 'integer'">
              <el-input-number
                :model-value="Number(getValue(spec))"
                :min="spec.min"
                :max="spec.max"
                :step="spec.step ?? (spec.type === 'integer' ? 1 : 0.1)"
                :precision="spec.type === 'integer' ? 0 : 2"
                :disabled="disabled"
                controls-position="right"
                @update:model-value="v => setValue(spec, v)"
              />
            </template>

            <!-- boolean -->
            <template v-else-if="spec.type === 'boolean'">
              <el-switch
                :model-value="Boolean(getValue(spec))"
                :disabled="disabled"
                @update:model-value="v => setValue(spec, Boolean(v))"
              />
            </template>

            <!-- select -->
            <template v-else-if="spec.type === 'select'">
              <el-select
                :model-value="getValue(spec)"
                :disabled="disabled"
                class="w-full"
                @update:model-value="v => setValue(spec, v)"
              >
                <el-option
                  v-for="opt in spec.options ?? []"
                  :key="String(opt.value)"
                  :label="getOptionLabel(opt)"
                  :value="opt.value"
                />
              </el-select>
            </template>

            <!-- multi_select -->
            <template v-else-if="spec.type === 'multi_select'">
              <el-select
                :model-value="Array.isArray(getValue(spec)) ? getValue(spec) : []"
                :disabled="disabled"
                multiple
                collapse-tags
                collapse-tags-tooltip
                class="w-full"
                @update:model-value="v => setValue(spec, v)"
              >
                <el-option
                  v-for="opt in spec.options ?? []"
                  :key="String(opt.value)"
                  :label="getOptionLabel(opt)"
                  :value="opt.value"
                />
              </el-select>
            </template>

            <!-- string -->
            <template v-else>
              <el-input
                :model-value="String(getValue(spec))"
                :disabled="disabled"
                @update:model-value="v => setValue(spec, v)"
              />
            </template>

            <span v-if="spec.unit" class="text-xs text-gray-500 shrink-0">{{ spec.unit }}</span>
          </div>
          <div v-if="getDesc(spec)" class="text-xs text-gray-400 leading-snug mt-0.5">
            {{ getDesc(spec) }}
          </div>
        </div>
      </el-form-item>

      <el-collapse v-if="advancedParams.length > 0" v-model="advancedOpen" class="mt-2">
        <el-collapse-item
          name="advanced"
          :title="locale.startsWith('zh') ? `高级参数 (${advancedParams.length})` : `Advanced Parameters (${advancedParams.length})`"
        >
          <el-form-item
            v-for="spec in advancedParams"
            :key="spec.key"
            :label="getLabel(spec)"
          >
            <div class="w-full">
              <div class="flex items-center gap-2 w-full">
                <template v-if="spec.type === 'number' || spec.type === 'integer'">
                  <el-input-number
                    :model-value="Number(getValue(spec))"
                    :min="spec.min"
                    :max="spec.max"
                    :step="spec.step ?? (spec.type === 'integer' ? 1 : 0.1)"
                    :precision="spec.type === 'integer' ? 0 : 2"
                    :disabled="disabled"
                    controls-position="right"
                    @update:model-value="v => setValue(spec, v)"
                  />
                </template>
                <template v-else-if="spec.type === 'boolean'">
                  <el-switch
                    :model-value="Boolean(getValue(spec))"
                    :disabled="disabled"
                    @update:model-value="v => setValue(spec, Boolean(v))"
                  />
                </template>
                <template v-else-if="spec.type === 'select'">
                  <el-select
                    :model-value="getValue(spec)"
                    :disabled="disabled"
                    class="w-full"
                    @update:model-value="v => setValue(spec, v)"
                  >
                    <el-option
                      v-for="opt in spec.options ?? []"
                      :key="String(opt.value)"
                      :label="getOptionLabel(opt)"
                      :value="opt.value"
                    />
                  </el-select>
                </template>
                <template v-else-if="spec.type === 'multi_select'">
                  <el-select
                    :model-value="Array.isArray(getValue(spec)) ? getValue(spec) : []"
                    :disabled="disabled"
                    multiple
                    class="w-full"
                    @update:model-value="v => setValue(spec, v)"
                  >
                    <el-option
                      v-for="opt in spec.options ?? []"
                      :key="String(opt.value)"
                      :label="getOptionLabel(opt)"
                      :value="opt.value"
                    />
                  </el-select>
                </template>
                <template v-else>
                  <el-input
                    :model-value="String(getValue(spec))"
                    :disabled="disabled"
                    @update:model-value="v => setValue(spec, v)"
                  />
                </template>
                <span v-if="spec.unit" class="text-xs text-gray-500 shrink-0">{{ spec.unit }}</span>
              </div>
              <div v-if="getDesc(spec)" class="text-xs text-gray-400 leading-snug mt-0.5">
                {{ getDesc(spec) }}
              </div>
            </div>
          </el-form-item>
        </el-collapse-item>
      </el-collapse>
    </el-form>
  </div>
</template>
